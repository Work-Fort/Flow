// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const flowItem = `{"combine_repo":"flow"}`

// Once a worker used up an account's quota, the workers of other items do not
// start on it either, although Allot still allows it.
func TestAccountCooldown_HoldsForEveryItem(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", flowItem)
	f.die("wi_a", domain.WorkerExitLimitReached)
	d := f.deathPayload(t, domain.AuditEventWorkerExited)
	if d.ExhaustedProvider != "anthropic" || d.ExhaustedAccount != "claude-a" || d.CooldownUntil == nil || !d.CooldownUntil.Equal(f.clock.Add(accountCooldown)) {
		t.Fatalf("worker_exited = %+v", d)
	}

	f.restartFlow(false) // it outlasts a restart of Flow
	f.startWith(t, "wi_b", "", flowItem)
	wantIDs(t, "offered", f.allot.offered(t), "claude-b:opus", "or:opus")
	if s := f.spec(t, "wi_b"); s.Env[envAllotAccount] != "claude-b" {
		t.Fatalf("spec = %+v", s)
	}
	// The skipped account does not count as a failover of the item.
	if p := spawnedPayload(t, f.store, "wi_b"); p["excluded_candidates"] != nil {
		t.Errorf("worker_spawned = %v", p)
	}

	f.clock = f.clock.Add(accountCooldown + time.Second)
	f.startWith(t, "wi_c", "", flowItem)
	wantIDs(t, "offered", f.allot.offered(t), "claude-a:opus", "claude-b:opus", "or:opus")
}

// The cooldown is the account's: it covers its other models, but not an account
// of the same name at another provider.
func TestAccountCooldown_CoversTheAccount(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	cand := func(id, provider, account string) string {
		return fmt.Sprintf(`{"id":%q,"credential_source":"secret","allot":{"provider":%q,"account":%q},"profile":{"runtime":"native","model":"m"}}`, id, provider, account)
	}
	f.hive.set = `{"strategy":"s","candidates":[` + strings.Join([]string{cand("x:1", "p", "x"), cand("x:2", "p", "x"), cand("q:1", "q", "x")}, ",") + `]}`
	f.startWith(t, "wi_a", "", flowItem)
	f.die("wi_a", domain.WorkerExitLimitReached)
	wantIDs(t, "offered", f.allot.offered(t), "q:1")
}

// Only a used-up quota starts a cooldown.
func TestAccountCooldown_NotForOtherExits(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", flowItem)
	f.die("wi_a", 1)
	f.startWith(t, "wi_b", "", flowItem)
	wantIDs(t, "offered", f.allot.offered(t), "claude-a:opus", "claude-b:opus", "or:opus")
}

// A start with every account in its cooldown waits until the first one ends,
// and does not boot a worker before.
func TestAccountCooldown_AllAccountsWait(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", flowItem)
	f.die("wi_a", domain.WorkerExitLimitReached)
	first := f.clock.Add(accountCooldown).UTC()
	f.die("wi_a", domain.WorkerExitLimitReached)
	f.die("wi_a", domain.WorkerExitLimitReached)
	started := len(f.ll.started)
	f.startWith(t, "wi_b", "", flowItem)
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_b")
	if err != nil || q.WaitingFor != domain.SpawnWaitBudget || !q.NextRetryAt.Equal(first) || len(q.ExcludedCandidates) != 0 || len(f.ll.started) != started {
		t.Fatalf("queued = %+v, %v; want a wait until %v", q, err, first)
	}
	f.clock = first // the others' cooldowns began a little later
	f.svc.retryQueuedSpawns(spawnWake{})
	wantIDs(t, "offered", f.allot.offered(t), "claude-a:opus")
}

// The notice of a wait for quota offers a restart to start at once. That ends
// the cooldowns for the restarted item only.
func TestAccountCooldown_RestartStartsNow(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", flowItem)
	for range 3 {
		f.die("wi_a", domain.WorkerExitLimitReached)
	}
	f.startWith(t, "wi_b", "", flowItem)
	f.startWith(t, "wi_c", "", flowItem)
	inst, err := f.store.GetInstance(context.Background(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{autoStartActor, ruleActor(inst), "alice"} {
		if st := f.info(t, "wi_b").State; st != WorkerStateWaitingBudget {
			t.Fatalf("wi_b is %s before the restart by %s", st, actor)
		}
		if _, err := f.svc.RestartItemWorker(context.Background(), "wi_b", actor); err != nil {
			t.Fatal(err)
		}
	}
	if s := f.spec(t, "wi_b"); s.Env[envAllotAccount] != "claude-a" {
		t.Errorf("spec = %+v", s)
	}
	if st := f.info(t, "wi_c").State; st != WorkerStateWaitingBudget {
		t.Errorf("wi_c is %s", st)
	}

	// Using the account up again starts a new cooldown, also for the item.
	f.die("wi_b", domain.WorkerExitLimitReached)
	wantIDs(t, "offered", f.allot.offered(t), "claude-b:opus", "or:opus")
}

// When Allot allows none of the other accounts for days, the start still looks
// at the account in its cooldown once that is over.
func TestAccountCooldown_EndsBeforeAllotsReset(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", flowItem)
	f.die("wi_a", domain.WorkerExitLimitReached)
	f.allot.answer = func(domain.QuotaSelectRequest) (string, error) {
		return fmt.Sprintf(`{"allow":false,"reason":"weekly limit reached","resetsAt":%d}`, f.clock.Add(72*time.Hour).UnixMilli()), nil
	}
	f.startWith(t, "wi_b", "", flowItem)
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_b")
	if err != nil || q.WaitingFor != domain.SpawnWaitBudget || !q.NextRetryAt.Equal(f.clock.Add(accountCooldown).UTC()) {
		t.Fatalf("queued = %+v, %v", q, err)
	}
}

// Local workers on Hive's accounts keep to the cooldown too.
func TestAccountCooldown_LocalAccounts(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("a"), chatGPT("b"))
	f.tokens["a"], f.tokens["b"] = f.clock, f.clock
	f.startWith(t, "wi_a", "", `{}`)
	f.die("wi_a", domain.WorkerExitLimitReached)
	f.startWith(t, "wi_b", "", `{}`)
	f.wantRunning(t, "wi_b", "b")
}
