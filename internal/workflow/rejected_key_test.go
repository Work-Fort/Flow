// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// restartLocal is restartFlow for a provider fixture.
func (f *queueFixture) restartLocal(async bool) {
	defaults := f.svc.workers.defaults
	f.restartFlow(async)
	f.svc.workers.defaults = defaults
}

// die ends an item's worker and lets Flow notice.
func (f *queueFixture) die(id string, code int) {
	f.clock = time.Now()
	f.l.kill(id, code, "")
	f.svc.SweepWorkerLiveness(context.Background())
}

func (f *queueFixture) newKey(t *testing.T, p *domain.AgentProvider, key string) {
	t.Helper()
	secret := domain.Secret(key)
	f.update(t, p, domain.AgentProviderPatch{Secret: &secret})
}

func (f *queueFixture) update(t *testing.T, p *domain.AgentProvider, patch domain.AgentProviderPatch) {
	t.Helper()
	if _, err := f.svc.UpdateAgentProvider(context.Background(), p.ID, &patch, "human"); err != nil {
		t.Fatal(err)
	}
}

func (f *queueFixture) wantStatus(t *testing.T, p *domain.AgentProvider, want domain.AgentProviderStatus) {
	t.Helper()
	got, err := f.svc.GetAgentProvider(context.Background(), p.ID)
	if err != nil || got.Status != want {
		t.Fatalf("provider = %+v, %v; want %s", got, err, want)
	}
}

// noticesFor returns the notices that mention an item.
func (f *queueFixture) noticesFor(id string) []string {
	return slices.DeleteFunc(f.chat.all(), func(m string) bool { return !strings.Contains(m, id) })
}

func TestRejectedKey_ItemsWaitForNewKey(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	other := f.addProvider(t, domain.AgentProviderAnthropic, "other")
	f.startWith(t, "wi_a", "", `{}`)
	f.startWith(t, "wi_b", "", `{}`)
	f.startWith(t, "wi_other", "", `{"agent_provider":"other"}`)

	f.die("wi_a", 77)
	f.startWith(t, "wi_c", "", `{}`) // never had a worker
	f.die("wi_b", 77)
	f.restartLocal(false)
	for range 3 {
		f.svc.ReconcileWorkerTeardowns(context.Background(), true)
		f.svc.SweepWorkerLiveness(context.Background())
		f.svc.retryQueuedSpawns(spawnWake{all: true})
	}
	f.wantStatus(t, p, domain.AgentProviderKeyRejected)
	f.wantStatus(t, other, domain.AgentProviderReady)
	wantIDs(t, "attempts", f.ll.attempts, "wi_a", "wi_b", "wi_other")
	wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1", "keep:wi_b@http://n1")
	for _, id := range []string{"wi_a", "wi_b", "wi_c"} {
		info := f.info(t, id)
		if info.State != WorkerStateWaitingProvider || info.SpawnQueue.LastError != `agent provider "work" rejected its API key` ||
			info.AgentProvider == nil || info.AgentProvider.Name != "work" || info.AgentProvider.Status != domain.AgentProviderKeyRejected {
			t.Errorf("%s = %+v, queue %+v", id, info, info.SpawnQueue)
		}
		msgs := f.noticesFor(id)
		if len(msgs) != 1 || !strings.Contains(msgs[0], `"work" rejected its API key`) || !strings.Contains(msgs[0], "flow providers update") ||
			strings.Contains(msgs[0], "workspace is kept") != (id != "wi_c") {
			t.Errorf("notices for %s = %q, want one about the key", id, msgs)
		}
	}
	if info := f.info(t, "wi_other"); info.State != domain.WorkerStateRunning || info.AgentProvider.Status != domain.AgentProviderReady {
		t.Errorf("wi_other = %+v", info)
	}

	// Nothing but a change that can help starts them.
	name, model := "work2", "m2"
	f.update(t, p, domain.AgentProviderPatch{Model: &model, Name: &name})
	if _, err := f.svc.SetDefaultAgentProvider(context.Background(), p.ID, "human"); err != nil {
		t.Fatal(err)
	}
	f.newKey(t, other, "key-other2")
	if len(f.ll.attempts) != 3 || len(f.noticesFor("wi_a")) != 1 {
		t.Fatalf("attempts = %v, notices = %v", f.ll.attempts, f.chat.all())
	}

	f.newKey(t, p, "key-good")
	f.wantStatus(t, p, domain.AgentProviderReady)
	slices.Sort(f.ll.started)
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_a", "wi_b", "wi_b", "wi_c", "wi_other")
	wantIDs(t, "queue", f.queued(t))
	for id, keep := range map[string]bool{"wi_a": true, "wi_b": true, "wi_c": false} {
		if s := f.spec(t, id); s.KeepWorkspace != keep || s.Secrets[0].Data.Reveal() != "key-good" {
			t.Errorf("%s: keep workspace = %v, want %v, with the new key", id, s.KeepWorkspace, keep)
		}
		if s := f.info(t, id).State; s != domain.WorkerStateRunning {
			t.Errorf("%s is %s", id, s)
		}
	}
	n := auditTypes(t, f.store, "ins_wk")
	if n[domain.AuditEventAgentProviderKeyRejected] != 1 || n[domain.AuditEventWorkerExited] != 2 || n[domain.AuditEventWorkerSpawnFailed] != 0 {
		t.Errorf("audits = %v", n)
	}
	events, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	texts := f.chat.all()
	for _, e := range events {
		texts = append(texts, string(e.Payload))
	}
	if strings.Contains(strings.Join(texts, "\n"), "key-") {
		t.Error("a notice or audit event reveals a key")
	}

	// The new key is bad too: that is another rejection, with another notice.
	f.die("wi_a", 77)
	if msgs := f.noticesFor("wi_a"); len(msgs) != 2 || len(f.ll.attempts) != 6 {
		t.Errorf("notices = %q, attempts = %v", msgs, f.ll.attempts)
	}
}

func TestRejectedKey_OtherFailuresAreCrashes(t *testing.T) {
	const signIn = "the model sign-in was rejected or is missing"
	for name, tc := range map[string]struct {
		code            int
		credentialsFile bool
	}{
		"other exit code":  {1, false},
		"credentials file": {77, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newProviderFixture(t, `{}`)
			p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
			f.svc.workers.defaults.AgentProviders.CredentialsFile = tc.credentialsFile
			f.startWith(t, "wi_a", "", `{}`)
			f.l.logs["wi_a"] = "invalid x-api-key (401)\n" // never a reason
			f.die("wi_a", tc.code)
			f.wantStatus(t, p, domain.AgentProviderReady)
			wantIDs(t, "queue", f.queued(t))
			wantIDs(t, "removals", f.l.teardowns, "wi_a@http://n1")
			msgs := f.chat.all()
			if len(msgs) != 1 || !strings.Contains(msgs[0], fmt.Sprintf("exit code %d", tc.code)) || strings.Contains(msgs[0], signIn) != (tc.code == 77) {
				t.Errorf("notices = %q", msgs)
			}
		})
	}
}

func TestRejectedKey_ChangedWhileWorkerRan(t *testing.T) {
	url := "http://localhost:2"
	secret := domain.Secret("key-new")
	for name, patch := range map[string]domain.AgentProviderPatch{"key": {Secret: &secret}, "base url": {BaseURL: &url}} {
		t.Run(name, func(t *testing.T) {
			f := newProviderFixture(t, `{}`)
			p := f.addProvider(t, domain.AgentProviderOpenAICompatible, "work")
			f.startWith(t, "wi_a", "", `{}`)
			f.update(t, p, patch)
			f.die("wi_a", 77)
			f.wantStatus(t, p, domain.AgentProviderReady)
			wantIDs(t, "started", f.ll.started, "wi_a", "wi_a")
			if !f.spec(t, "wi_a").KeepWorkspace || len(f.chat.all()) != 0 {
				t.Errorf("notices = %q; want a silent start in the old workspace", f.chat.all())
			}
			f.die("wi_a", 77) // now it is about the current settings
			f.wantStatus(t, p, domain.AgentProviderKeyRejected)
			wantIDs(t, "started", f.ll.started, "wi_a", "wi_a")
		})
	}
}

func TestRejectedKey_WaitingForSlotToo(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.ll.limit = 1
	f.startWith(t, "wi_a", "", `{}`)
	f.startWith(t, "wi_b", "", `{}`) // waits for the slot
	f.die("wi_a", 77)
	if s := f.info(t, "wi_b").State; s != WorkerStateWaitingProvider {
		t.Fatalf("wi_b is %s", s)
	}
	if msgs := f.noticesFor("wi_b"); len(msgs) != 2 || !strings.Contains(msgs[1], "rejected its API key") {
		t.Errorf("notices = %q", msgs)
	}
	// Only one of them fits: the other keeps its place and its workspace.
	f.newKey(t, p, "key-good")
	for _, id := range slices.Clone(f.ll.started[1:]) {
		f.move(t, id, "trn_df_review")
	}
	slices.Sort(f.ll.started)
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_a", "wi_b")
	if !f.spec(t, "wi_a").KeepWorkspace {
		t.Error("wi_a lost its workspace")
	}
}

func TestRejectedKey_LeavingTheStepRemovesTheWorkspace(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.startWith(t, "wi_a", "", `{}`)
	f.die("wi_a", 77)
	f.move(t, "wi_a", "trn_df_review")
	f.newKey(t, p, "key-good")
	wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1", "wi_a@http://n1")
	wantIDs(t, "started", f.ll.started, "wi_a")
}

// The old worker must be gone before the next one starts, or its late removal
// would hit that one. Until then, and while the engine is away, the item keeps
// its place.
func TestRejectedKey_RuntimeOutage(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.startWith(t, "wi_a", "", `{}`)
	down := fmt.Errorf("engine: %w", domain.ErrRuntimeUnavailable)
	f.l.teardownErrs = []error{down, down}
	f.die("wi_a", 77)
	if s := f.info(t, "wi_a").State; s != WorkerStateWaitingProvider {
		t.Fatalf("state = %s, although the old worker is only left over", s)
	}
	f.newKey(t, p, "key-good")
	wantIDs(t, "started", f.ll.started, "wi_a")
	f.ll.fail["wi_a"] = down
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	wantIDs(t, "queue", f.queued(t), "wi_a")
	if rec := f.teardownOf("wi_a"); rec != nil {
		t.Fatalf("teardown = %+v", rec)
	}
	delete(f.ll.fail, "wi_a")
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_a")
	wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1", "keep:wi_a@http://n1", "keep:wi_a@http://n1")
	if !f.spec(t, "wi_a").KeepWorkspace || len(f.chat.all()) != 1 {
		t.Errorf("notices = %q", f.chat.all())
	}
}

func (f *queueFixture) teardownOf(id string) *domain.WorkerTeardown {
	rec, err := f.store.GetWorkerTeardown(context.Background(), id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return rec
}

// Flow stops after it has queued the next start: the removed worker must not
// count as a crash, which would remove the workspace.
func TestRejectedKey_FlowStopsWhileRequeuing(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.startWith(t, "wi_a", "", `{}`)
	if _, err := f.store.SetAgentProviderStatus(context.Background(), p.ID, 1, domain.AgentProviderKeyRejected); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.putQueuedSpawn(context.Background(), domain.WorkerSpec{WorkItemID: "wi_a", InstanceID: "ins_wk", KeepWorkspace: true}, &rejectedKeyError{name: "work"}); err != nil {
		t.Fatal(err)
	}
	f.l.vanish("wi_a")
	f.clock = time.Now()
	f.restartLocal(false)
	f.svc.SweepWorkerLiveness(context.Background())
	wantIDs(t, "queue", f.queued(t), "wi_a")
	wantIDs(t, "removals", f.l.teardowns)
	f.newKey(t, p, "key-good")
	if !f.spec(t, "wi_a").KeepWorkspace {
		t.Error("the workspace was not kept")
	}
}

func TestRejectedKey_Concurrent(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	ids := []string{"wi_a", "wi_b", "wi_c", "wi_d"}
	for _, id := range ids {
		f.startWith(t, id, "", `{}`)
	}
	f.restartLocal(true)
	for _, id := range ids {
		f.l.kill(id, 77, "")
	}
	f.svc.SweepWorkerLiveness(context.Background())
	f.newKey(t, p, "key-good") // before, between or after the deaths are handled
	f.svc.WaitWorkers()
	if got, _ := f.svc.GetAgentProvider(context.Background(), p.ID); got.Status != domain.AgentProviderReady {
		t.Fatalf("status = %s", got.Status)
	}
	for _, id := range ids {
		if s := f.info(t, id).State; s != domain.WorkerStateRunning {
			t.Errorf("%s is %s", id, s)
		}
		if s := f.spec(t, id); !s.KeepWorkspace || s.Secrets[0].Data.Reveal() != "key-good" {
			t.Errorf("%s started without its workspace or the new key", id)
		}
	}
	if len(f.ll.started) != 2*len(ids) {
		t.Errorf("started = %v", f.ll.started)
	}
}
