// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// people is a principal directory; err, when set, is its answer.
type people struct{ err error }

func (p *people) ListPrincipals(context.Context) ([]domain.Principal, error) {
	return []domain.Principal{
		{Kind: "user", Principal: "sub-kaz", Username: "kaz", DisplayName: "Kaz W"},
		{Kind: "agent", Principal: "ag-dev", Username: "flow-dev"},
		{Kind: "user", Principal: "sub-twin", Username: "twin"},
		{Kind: "agent", Principal: "ag-twin", Username: "twin"},
	}, p.err
}

func personNotices(c *recordingChat, itemID string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, x := range c.notices {
		if strings.Contains(x.Content, "No worker started for "+itemID) && strings.Contains(x.Content, "Kaz W is assigned") {
			n++
		}
	}
	return n
}

func assign(t *testing.T, svc *Service, id, who string) {
	t.Helper()
	if _, err := svc.PatchWorkItem(context.Background(), id, &domain.WorkItemPatch{AssignedAgentID: &who}); err != nil {
		t.Fatal(err)
	}
	svc.WaitAutoStart()
	svc.WaitWorkers()
}

func TestAssignedPerson(t *testing.T) {
	svc := New(nil, nil, evaluators.New()).WithPrincipals(&people{})
	for who, want := range map[string]string{"": "", "sub-kaz": "Kaz W", "KAZ": "Kaz W", "ag-dev": "", "flow-dev": "", "sub-twin": "twin"} {
		if got, err := svc.assignedPerson(context.Background(), &domain.WorkItem{AssignedAgentID: who}); err != nil || got != want {
			t.Errorf("%q: %q, %v, want %q", who, got, err, want)
		}
	}
	unknown := func(name string, svc *Service, who string) {
		t.Helper()
		w := &domain.WorkItem{AssignedAgentID: who}
		if got, err := svc.assignedPerson(context.Background(), w); err == nil || got != "" {
			t.Errorf("%s: %q, %v, want an error", name, got, err)
		}
		if _, waits := svc.waitsForPerson(context.Background(), w); waits {
			t.Errorf("%s: the start waits", name)
		}
	}
	unknown("not in the directory", svc, "nobody")
	unknown("ambiguous name", svc, "twin")
	unknown("hive down", New(nil, nil, evaluators.New()).WithPrincipals(&people{err: errors.New("down")}), "sub-kaz")
	unknown("no directory", New(nil, nil, evaluators.New()), "sub-kaz")
}

// Auto start passes a person's item over with one notice and starts the next
// one; clearing the assignee starts it.
func TestPerson_AutoStart(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true,"max_parallel":2,"notify_channel":"c"}`)
	f.svc.WithPrincipals(&people{})
	f.add(t, "wi_a", func(w *domain.WorkItem) { w.AssignedAgentID = "sub-kaz" })
	f.notStarted(t, "wi_a")
	f.add(t, "wi_b", nil)
	f.started(t, "wi_b")
	f.svc.CheckAutoStart(context.Background(), "ins_wk")
	f.svc.WaitAutoStart()
	if n := personNotices(f.chat, "wi_a"); n != 1 || f.spawns() != 1 {
		t.Errorf("notices = %d, spawns = %d, want 1 and 1", n, f.spawns())
	}
	if info, err := f.svc.InspectItemWorker(context.Background(), "wi_a"); err != nil || info.State != WorkerStateWaitingPerson || info.WaitingForPerson != "Kaz W" {
		t.Errorf("inspect = %+v, %v", info, err)
	}
	assign(t, f.svc, "wi_a", "")
	f.started(t, "wi_a")
	if f.spawns() != 2 {
		t.Errorf("spawns = %d, want 2", f.spawns())
	}
}

func TestPerson_AutoStartWithoutHive(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	f.svc.WithPrincipals(&people{err: errors.New("down")})
	f.add(t, "wi_a", func(w *domain.WorkItem) { w.AssignedAgentID = "sub-kaz" })
	f.started(t, "wi_a")
}

// An unblocked item in the first step waits for the person and starts once an
// agent is assigned. The sweep at daemon start passes it over, too.
func TestPerson_Unblocked(t *testing.T) {
	f := newUnblockFixture(t, `{"auto_start":"unblocked","notify_channel":"c"}`)
	f.svc.WithPrincipals(&people{})
	f.blocked(t, "stp_df_triage", func(w *domain.WorkItem) { w.AssignedAgentID = "sub-kaz" })
	f.close(t, "wi_b1", "wi_b2")
	f.want(t, "stp_df_triage", 0)
	f.svc.RunAutoStart(context.Background())
	f.svc.WaitAutoStart()
	f.want(t, "stp_df_triage", 0)
	if n := personNotices(f.chat, "wi_a"); n != 1 {
		t.Errorf("notices = %d, want 1", n)
	}
	assign(t, f.svc, "wi_a", "ag-dev")
	f.want(t, "stp_df_in_progress", 1)
}

// An item parked in a worker step gets no worker when it is unblocked, nor when
// it is assigned to an agent, but on the next restart.
func TestPerson_UnblockedParked(t *testing.T) {
	f := newUnblockFixture(t, `{"auto_start":"unblocked","notify_channel":"c"}`)
	f.svc.WithPrincipals(&people{})
	f.blocked(t, "stp_df_in_progress", func(w *domain.WorkItem) { w.AssignedAgentID = "sub-kaz" })
	f.close(t, "wi_b1", "wi_b2")
	f.want(t, "stp_df_in_progress", 0)
	assign(t, f.svc, "wi_a", "ag-dev")
	f.want(t, "stp_df_in_progress", 0)
	if _, err := f.svc.RestartItemWorker(context.Background(), "wi_a", "a"); err != nil {
		t.Fatal(err)
	}
	f.svc.WaitWorkers()
	f.want(t, "stp_df_in_progress", 1)
}

// Entering a worker step moves the item without a worker; a restart is refused
// until an agent is assigned.
func TestPerson_WorkerStep(t *testing.T) {
	ctx := context.Background()
	f := newQueueFixture(t, false)
	f.svc.WithPrincipals(&people{})
	f.ll.limit = 10
	if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_a", InstanceID: "ins_wk", Title: "A", AssignedAgentID: "sub-kaz",
		CurrentStepID: "stp_df_triage", Fields: withBranch(t, `{"combine_repo":"flow","notify_channel":"c"}`)}); err != nil {
		t.Fatal(err)
	}
	f.move(t, "wi_a", "trn_df_start")
	if got := f.step(t, "wi_a"); got != "stp_df_in_progress" || len(f.ll.attempts) != 0 {
		t.Fatalf("step = %s, attempts = %v", got, f.ll.attempts)
	}
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaitingPerson || info.SpawnQueue != nil {
		t.Fatalf("info = %+v", info)
	}
	if _, err := f.svc.RestartItemWorker(ctx, "wi_a", "a"); !errors.Is(err, domain.ErrInvalidState) || !strings.Contains(err.Error(), "Kaz W") {
		t.Fatalf("restart = %v", err)
	}
	if n := personNotices(f.chat, "wi_a"); n != 1 {
		t.Errorf("notices = %d, want 1", n)
	}
	assign(t, f.svc, "wi_a", "ag-dev")
	if info := f.info(t, "wi_a"); info.State == WorkerStateWaitingPerson || len(f.ll.attempts) != 0 {
		t.Fatalf("after the assignment: state %s, attempts %v", info.State, f.ll.attempts)
	}
	if _, err := f.svc.RestartItemWorker(ctx, "wi_a", "a"); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "started", f.ll.started, "wi_a")

	// A person who takes over a running worker's item does not stop it.
	assign(t, f.svc, "wi_a", "sub-kaz")
	if info := f.info(t, "wi_a"); info.State != domain.WorkerStateRunning {
		t.Errorf("running worker: state %s", info.State)
	}
}

// A start that waits for a slot is dropped when a person takes the item.
func TestPerson_QueuedStart(t *testing.T) {
	f := newQueueFixture(t, false)
	f.svc.WithPrincipals(&people{})
	f.start(t, "wi_a", domain.PriorityNormal) // the fixture's worker has the only slot
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaiting {
		t.Fatalf("state = %s", info.State)
	}
	assign(t, f.svc, "wi_a", "sub-kaz")
	f.ll.limit = 10
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if slices.Contains(f.ll.started, "wi_a") {
		t.Fatalf("started = %v", f.ll.started)
	}
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaitingPerson || info.SpawnQueue != nil {
		t.Errorf("info = %+v", info)
	}
}
