// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// onBothStores runs a test on SQLite and on a Postgres database of its own.
func onBothStores(t *testing.T, test func(*testing.T, domain.Store)) {
	t.Run("sqlite", func(t *testing.T) {
		s, err := sqlite.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		test(t, s)
	})
	t.Run("postgres", func(t *testing.T) {
		u, err := url.Parse(os.Getenv("FLOW_DB"))
		if err != nil || u.Host == "" {
			t.Fatal("FLOW_DB is not set to a Postgres URL; `mise run test` sets a default")
		}
		admin, err := sql.Open("pgx", u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.Close() })
		// The Postgres store's own tests reset FLOW_DB while this runs.
		name := "flow_slots_" + strings.ToLower(rand.Text())
		if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		})
		u.Path = "/" + name
		s, err := postgres.Open(u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		test(t, s)
	})
}

// slotFixture has a node for limit workers and instances with slot settings.
type slotFixture struct{ *queueFixture }

func newSlotFixture(t *testing.T, store domain.Store, limit int, configs map[string]string) *slotFixture {
	t.Helper()
	lf := &livenessFixture{workerFixture: newWorkerFixtureOn(t, store, `{}`, `{}`, false), l: newInspectingLauncher(), chat: &recordingChat{}}
	f := &slotFixture{&queueFixture{livenessFixture: lf, clock: time.Now(),
		ll: &limitedLauncher{inspectingLauncher: lf.l, limit: limit, fail: map[string]error{}}}}
	f.restartFlow(false)
	for id, cfg := range configs {
		if err := store.CreateInstance(context.Background(), &domain.WorkflowInstance{
			ID: id, TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "team_1", Name: id,
			IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_" + id, InstanceID: id, AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *slotFixture) startIn(t *testing.T, inst, id string, p domain.Priority) {
	t.Helper()
	f.clock = f.clock.Add(time.Second)
	if err := f.store.CreateWorkItem(context.Background(), &domain.WorkItem{ID: id, InstanceID: inst, Title: "T " + id,
		CurrentStepID: "stp_df_triage", Priority: p, Fields: withBranch(t, `{"combine_repo":"flow"}`)}); err != nil {
		t.Fatal(err)
	}
	f.move(t, id, "trn_df_start")
}

func (f *slotFixture) finish(t *testing.T, id string) {
	t.Helper()
	f.move(t, id, "trn_df_review")
}

func (f *slotFixture) wantReason(t *testing.T, id string, position, waiting int, reason string) {
	t.Helper()
	q := f.info(t, id).SpawnQueue
	if q == nil || q.Position != position || q.Waiting != waiting || q.Reason != reason {
		t.Fatalf("%s: queue = %+v, want %d of %d, %q", id, q, position, waiting, reason)
	}
}

func TestWorkerSlots_PriorityOrder(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newSlotFixture(t, store, 1, map[string]string{
			"ins_first": `{"slot_priority":20}`, "ins_mid": `{"slot_priority":10}`, "ins_plain": `{}`, "ins_last": `{"slot_priority":-5}`,
		})
		f.startIn(t, "ins_plain", "wi_running", domain.PriorityNormal)
		f.startIn(t, "ins_last", "wi_last", domain.PriorityCritical)
		f.startIn(t, "ins_plain", "wi_plain", domain.PriorityCritical)
		f.startIn(t, "ins_mid", "wi_mid", domain.PriorityCritical)
		f.startIn(t, "ins_first", "wi_first_old", domain.PriorityNormal)
		f.startIn(t, "ins_first", "wi_first_new", domain.PriorityNormal)
		f.startIn(t, "ins_first", "wi_first_high", domain.PriorityHigh)
		want := []string{"wi_first_high", "wi_first_old", "wi_first_new", "wi_mid", "wi_plain", "wi_last"}
		wantIDs(t, "queue", f.queued(t), want...)
		f.wantReason(t, "wi_first_high", 1, 6, "next in line for a free slot")
		f.wantReason(t, "wi_first_new", 3, 6, "2 ahead in the queue")
		f.wantReason(t, "wi_plain", 5, 6, "4 ahead in the queue, 4 from teams with a higher slot priority")

		f.ll.started = nil
		f.finish(t, "wi_running")
		for i, id := range want {
			wantIDs(t, "started", f.ll.started, want[:i+1]...)
			f.finish(t, id)
		}
	})
}

func TestWorkerSlots_ShareHoldsWhileOthersWait(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newSlotFixture(t, store, 3, map[string]string{"ins_a": `{"slot_priority":30,"slot_share":2}`, "ins_b": `{}`})
		// Nobody else waits, so ins_a may use every slot.
		for _, id := range []string{"wi_a1", "wi_a2", "wi_a3", "wi_a4", "wi_a5"} {
			f.startIn(t, "ins_a", id, domain.PriorityCritical)
		}
		wantIDs(t, "alone", f.ll.started, "wi_a1", "wi_a2", "wi_a3")
		f.wantReason(t, "wi_a4", 1, 2, "next in line for a free slot")

		f.startIn(t, "ins_b", "wi_b1", domain.PriorityLow)
		f.startIn(t, "ins_b", "wi_b2", domain.PriorityLow)
		wantIDs(t, "queue", f.queued(t), "wi_a4", "wi_a5", "wi_b1", "wi_b2")
		f.wantReason(t, "wi_a4", 1, 4, "team is using 3 slots, more than its share of 2")

		f.ll.started = nil
		f.finish(t, "wi_a1") // ins_a still has 2 of 2
		wantIDs(t, "at the share", f.ll.started, "wi_b1")
		f.wantReason(t, "wi_a4", 1, 3, "team is using its 2 of 2 shared slots")
		f.finish(t, "wi_a2") // below its share, and first by priority
		wantIDs(t, "below the share", f.ll.started, "wi_b1", "wi_a4")
		f.finish(t, "wi_b1")
		wantIDs(t, "at the share again", f.ll.started, "wi_b1", "wi_a4", "wi_b2")
		f.finish(t, "wi_b2") // nobody else waits any more
		wantIDs(t, "alone again", f.ll.started, "wi_b1", "wi_a4", "wi_b2", "wi_a5")
		wantIDs(t, "queue", f.queued(t))
		// Passed over is not failed.
		if n := auditTypes(t, f.store, "ins_a")[domain.AuditEventWorkerSpawnFailed]; n != 0 {
			t.Fatalf("worker_spawn_failed audits = %d", n)
		}
	})
}

func TestWorkerSlots_NoSlotStaysEmpty(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newSlotFixture(t, store, 2, map[string]string{"ins_a": `{"slot_priority":1,"slot_share":1}`, "ins_b": `{"slot_share":1}`, "ins_c": `{}`})
		f.startIn(t, "ins_a", "wi_a1", domain.PriorityNormal)
		f.startIn(t, "ins_b", "wi_b1", domain.PriorityNormal)
		f.startIn(t, "ins_b", "wi_b2", domain.PriorityCritical)
		f.startIn(t, "ins_a", "wi_a2", domain.PriorityNormal)
		wantIDs(t, "started", f.ll.started, "wi_a1", "wi_b1")

		// Both teams are at their share: a new slot is used anyway, in order.
		f.ll.limit = 3
		f.svc.retryQueuedSpawns(spawnWake{all: true})
		wantIDs(t, "started", f.ll.started, "wi_a1", "wi_b1", "wi_a2")

		// A start that waits for a device could not use the slot.
		f.ll.fail["wi_c1"] = domain.ErrRemoteDeviceBusy
		f.startIn(t, "ins_c", "wi_c1", domain.PriorityCritical)
		f.ll.limit = 4
		f.svc.retryQueuedSpawns(spawnWake{all: true})
		wantIDs(t, "started", f.ll.started, "wi_a1", "wi_b1", "wi_a2", "wi_b2")

		// Nor could one that fails for good.
		f.startIn(t, "ins_a", "wi_a3", domain.PriorityNormal)
		f.startIn(t, "ins_c", "wi_c2", domain.PriorityNormal)
		f.ll.fail["wi_c2"] = errors.New("image not permitted")
		f.finish(t, "wi_b2")
		wantIDs(t, "started", f.ll.started, "wi_a1", "wi_b1", "wi_a2", "wi_b2", "wi_a3")
	})
}

func TestWorkerSlots_DeadWorkerDoesNotCount(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newSlotFixture(t, store, 2, map[string]string{"ins_a": `{"slot_priority":1,"slot_share":1}`, "ins_b": `{}`})
		f.startIn(t, "ins_a", "wi_a1", domain.PriorityNormal)
		f.startIn(t, "ins_b", "wi_b1", domain.PriorityNormal)
		f.startIn(t, "ins_b", "wi_b2", domain.PriorityNormal)
		f.startIn(t, "ins_a", "wi_a2", domain.PriorityNormal)
		f.l.kill("wi_a1", 1, "oom")
		f.svc.SweepWorkerLiveness(context.Background())
		wantIDs(t, "started", f.ll.started, "wi_a1", "wi_b1", "wi_a2")
	})
}

func TestCheckInstanceWorkerSlots(t *testing.T) {
	svc := New(nil, nil, evaluators.New())
	check := func(cfg string) error {
		return svc.CheckInstanceWorkerSlots([]domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}})
	}
	for _, s := range []string{`{}`, `{"slot_priority":-3}`, `{"slot_priority":30,"slot_share":4}`, `{"slot_share":0}`} {
		if err := check(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for s, key := range map[string]string{`{"slot_share":-1}`: "slot_share", `{"slot_share":1.5}`: "slot_share", `{"slot_priority":"high"}`: "slot_priority"} {
		if err := check(s); !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: err = %v", s, err)
		}
	}
}
