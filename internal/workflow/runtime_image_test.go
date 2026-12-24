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

func TestRuntimeImage_FollowsProfileRuntime(t *testing.T) {
	for _, tc := range []struct{ name, cfg, candidate, asked, want string }{
		{"acp, tool set of the usual image", `{}`, "claude-a:opus", "claude-acp||acp", "adjutant-acp"},
		{"native, tool set of the usual image", `{}`, "or:opus", "native||acp", "adjutant-native"},
		{"tool_set wins over the pinned image", `{"image":"pinned","tool_set":" video "}`, "or:opus", "native|video|", "native-video"},
		{"image_by_runtime is ignored", `{"image_by_runtime":{"native":"old"}}`, "or:opus", "native||acp", "adjutant-native"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRoutingFixture(t, tc.cfg)
			f.allot.answer = selectID(tc.candidate)
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			if got := f.spec(t, "wi_a").Image; got != tc.want || !slices.Equal(f.images.reqs, []string{tc.asked}) {
				t.Errorf("image = %q, asked %q; want %q, %q", got, f.images.reqs, tc.want, tc.asked)
			}
			if p := spawnedPayload(t, f.store, "wi_a"); p["image_fallback"] != nil {
				t.Errorf("worker_spawned = %v", p)
			}
		})
	}
}

// Only when Hive cannot say does a worker run on the pinned image.
func TestRuntimeImage_PinWhenHiveCannotSay(t *testing.T) {
	f := newRoutingFixture(t, `{"image":"pinned","tool_set":"dev"}`)
	f.images.err = errors.New("hive api error 503")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if got := f.spec(t, "wi_a").Image; got != "pinned" {
		t.Errorf("image = %q", got)
	}
	if p := spawnedPayload(t, f.store, "wi_a"); p["image_fallback"] != "hive api error 503" {
		t.Errorf("worker_spawned = %v", p)
	}

	// An answer without an image counts as none.
	g := newRoutingFixture(t, `{"image":"pinned","tool_set":"dev"}`)
	g.images.images["claude-acp/dev"] = ""
	g.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if got := g.spec(t, "wi_a").Image; got != "pinned" {
		t.Errorf("image = %q", got)
	}
}

// Without a fitting image the item waits with one notice, and never runs on the
// pinned image.
func TestRuntimeImage_WaitsWhenNoneFits(t *testing.T) {
	f := newRoutingFixture(t, `{"image":"pinned","tool_set":"office","notify_channel":"flow"}`)
	f.allot.answer = selectID("or:opus")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	const reason = "no claude-acp or native image for tool set office"
	waits := func(when string) {
		t.Helper()
		info := f.info(t, "wi_a")
		if info.State != WorkerStateWaitingImage || info.SpawnQueue == nil || info.SpawnQueue.LastError != reason {
			t.Fatalf("%s: info = %+v, queue = %+v", when, info, info.SpawnQueue)
		}
		if n := f.noticesFor("wi_a"); len(n) != 1 || !strings.Contains(n[0], reason) {
			t.Fatalf("%s: notices = %q", when, n)
		}
		wantIDs(t, when+": attempts", f.ll.attempts)
	}
	waits("at first")

	// It is not due before the interval has passed.
	asked := len(f.images.reqs)
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if len(f.images.reqs) != asked {
		t.Fatal("Hive was asked again too early")
	}
	due := func() {
		f.clock = f.clock.Add(imageRecheckInterval + time.Second)
		f.svc.retryQueuedSpawns(spawnWake{})
	}
	due()
	if len(f.images.reqs) != asked+2 { // once per runtime
		t.Fatalf("Hive was asked %d times, want %d", len(f.images.reqs), asked+2)
	}
	waits("still none")

	// Hive being down meanwhile changes nothing.
	f.hive.err = fmt.Errorf("hive: %w", domain.ErrRuntimeUnavailable)
	due()
	waits("Hive down")
	f.hive.err = nil

	// It holds nobody back, and starts once Hive has the image.
	f.images.images["native/office"] = "native-office"
	due()
	if got := f.spec(t, "wi_a").Image; got != "native-office" {
		t.Errorf("image = %q", got)
	}
	if _, err := f.store.GetQueuedSpawn(context.Background(), "wi_a"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("still queued: %v", err)
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventWorkerSpawnFailed] != 0 || n[domain.AuditEventWorkerSpawned] != 1 {
		t.Errorf("audits = %v", n)
	}
}

// A restart asks Hive at once and keeps the workspace of a worker that ran.
func TestRuntimeImage_RestartKeepsWorkspace(t *testing.T) {
	f := newRoutingFixture(t, `{"tool_set":"dev"}`)
	f.allot.answer = func(req domain.QuotaSelectRequest) (string, error) {
		return selectID(req.Candidates[len(req.Candidates)-1].ID)(req)
	}
	delete(f.images.images, "claude-acp/dev")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	f.die("wi_a", domain.WorkerExitLimitReached) // the next candidate runs claude-acp
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaitingImage {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	f.images.images["claude-acp/dev"] = "adjutant-acp"
	if _, err := f.svc.RestartItemWorker(context.Background(), "wi_a", "human"); err != nil {
		t.Fatal(err)
	}
	if s := f.spec(t, "wi_a"); !s.KeepWorkspace || s.Image != "adjutant-acp" || s.Env[envAllotAccount] == "" {
		t.Errorf("spec = %+v", s)
	}
}

// A candidate whose runtime has no image is skipped, and only for this start.
func TestRuntimeImage_SkipsCandidateWithoutImage(t *testing.T) {
	f := newRoutingFixture(t, `{"tool_set":"dev"}`)
	delete(f.images.images, "claude-acp/dev")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", f.allot.offered(t), "or:opus")
	// Two candidates run claude-acp, but Hive is asked once for it.
	wantIDs(t, "asked", f.images.reqs, "claude-acp|dev|", "native|dev|")
	if s := f.spec(t, "wi_a"); s.Image != "adjutant-native" || s.Env[envAllotAccount] != "or" {
		t.Errorf("spec = %+v", s)
	}
	p := spawnedPayload(t, f.store, "wi_a")
	if p["candidate_id"] != "or:opus" || fmt.Sprint(p["excluded_candidates"]) != "[claude-a:opus claude-b:opus]" ||
		fmt.Sprint(p["excluded_reasons"]) != "map[claude-a:opus:no_image claude-b:opus:no_image]" {
		t.Errorf("worker_spawned = %v", p)
	}

	// Hive has the image by the time the account runs out.
	f.images.images["claude-acp/dev"] = "adjutant-acp"
	f.die("wi_a", domain.WorkerExitLimitReached)
	wantIDs(t, "offered after the failover", f.allot.offered(t), "claude-a:opus", "claude-b:opus")
	if p := spawnedPayload(t, f.store, "wi_a"); fmt.Sprint(p["excluded_candidates"]) != "[or:opus]" || p["excluded_reasons"] != nil {
		t.Errorf("worker_spawned after the failover = %v", p)
	}
}

// A start that is queued after routing does not keep the skipped candidates.
func TestRuntimeImage_QueuedStartForgetsSkipped(t *testing.T) {
	f := newRoutingFixture(t, `{"tool_set":"dev"}`)
	delete(f.images.images, "claude-acp/dev")
	f.ll.limit = 0
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || q.WaitingFor != domain.SpawnWaitSlot || len(q.ExcludedCandidates) != 0 {
		t.Fatalf("queued = %+v, %v", q, err)
	}
}

// When the candidates with an image have no quota, the wait for quota is short
// enough to notice a new image.
func TestRuntimeImage_NoQuotaForTheRest(t *testing.T) {
	f := newRoutingFixture(t, `{"tool_set":"dev"}`)
	delete(f.images.images, "claude-acp/dev")
	f.allot.answer = func(req domain.QuotaSelectRequest) (string, error) {
		if req.Candidates[0].ID == "claude-a:opus" {
			return selectFirstOffered(req)
		}
		return fmt.Sprintf(`{"allow":false,"reason":"weekly limit reached","resetsAt":%d}`, f.clock.Add(48*time.Hour).UnixMilli()), nil
	}
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || q.WaitingFor != domain.SpawnWaitBudget || !q.NextRetryAt.Equal(f.clock.Add(imageRecheckInterval).UTC()) ||
		!strings.Contains(q.LastError, "weekly limit reached") || !strings.Contains(q.LastError, "no claude-acp image for tool set dev") {
		t.Fatalf("queued = %+v, %v", q, err)
	}
	f.images.images["claude-acp/dev"] = "adjutant-acp"
	f.clock = q.NextRetryAt.Add(time.Second)
	f.svc.retryQueuedSpawns(spawnWake{})
	if s := f.spec(t, "wi_a"); s.Image != "adjutant-acp" {
		t.Errorf("spec = %+v", s)
	}
}

// Hive failing after it had no image for the first choice still falls back to
// the usual image for the second.
func TestRuntimeImage_PinAfterSkip(t *testing.T) {
	f := newRoutingFixture(t, `{"image":"pinned","tool_set":"dev"}`)
	delete(f.images.images, "claude-acp/dev")
	f.images.images["native/dev"] = "" // an answer that says nothing
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := f.spec(t, "wi_a"); s.Image != "pinned" || s.Env[envAllotAccount] != "or" {
		t.Errorf("spec = %+v", s)
	}
	if p := spawnedPayload(t, f.store, "wi_a"); p["image_fallback"] == nil || p["excluded_reasons"] == nil {
		t.Errorf("worker_spawned = %v", p)
	}
}

// waitForImageWithoutQuota starts wi_a on or:opus, whose account then runs out,
// while Hive has no image for the other candidates.
func waitForImageWithoutQuota(t *testing.T) *routingFixture {
	t.Helper()
	f := newRoutingFixture(t, `{"tool_set":"dev"}`)
	delete(f.images.images, "claude-acp/dev")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	f.die("wi_a", domain.WorkerExitLimitReached)
	f.wantImageWait(t, 0, "or:opus")
	return f
}

func (f *routingFixture) wantImageWait(t *testing.T, readmitted int, excluded ...string) {
	t.Helper()
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || q.WaitingFor != domain.SpawnWaitImage || !slices.Equal(q.ExcludedCandidates, excluded) || q.ReadmittedCandidates != readmitted {
		t.Fatalf("queued = %+v, %v; want an image wait without %q, %d readmitted", q, err, excluded, readmitted)
	}
}

func (f *routingFixture) recheckImage() {
	f.clock = f.clock.Add(imageRecheckInterval + time.Second)
	f.svc.retryQueuedSpawns(spawnWake{})
}

// noQuotaFor makes Allot deny a request that offers only candidate id.
func noQuotaFor(id string) func(domain.QuotaSelectRequest) (string, error) {
	return func(req domain.QuotaSelectRequest) (string, error) {
		if len(req.Candidates) == 1 && req.Candidates[0].ID == id {
			return `{"allow":false,"reason":"weekly limit reached"}`, nil
		}
		return selectFirstOffered(req)
	}
}

// An account that ran out may be used again once its quota is back, although
// the other candidates still have no image.
func TestRuntimeImage_QuotaBackWhileWaiting(t *testing.T) {
	f := waitForImageWithoutQuota(t)

	f.allot.answer = noQuotaFor("or:opus")
	f.recheckImage()
	f.wantImageWait(t, 0, "or:opus")

	// Allot being down says nothing about the quota.
	f.allot.answer = func(domain.QuotaSelectRequest) (string, error) { return "", domain.ErrRuntimeUnavailable }
	f.recheckImage()
	f.wantImageWait(t, 0, "or:opus")
	if n := len(f.ll.started); n != 1 {
		t.Fatalf("started %d workers before the quota was back", n)
	}

	f.allot.answer = selectFirstOffered
	f.recheckImage()
	if s := f.spec(t, "wi_a"); len(f.ll.started) != 2 || s.Env[envAllotAccount] != "or" || s.Image != "adjutant-native" || !s.KeepWorkspace {
		t.Fatalf("started = %v, spec = %+v", f.ll.started, s)
	}
	p := spawnedPayload(t, f.store, "wi_a")
	if p["candidate_id"] != "or:opus" || p["readmitted_candidates"] != 1.0 || fmt.Sprint(p["excluded_candidates"]) != "[claude-a:opus claude-b:opus]" {
		t.Errorf("worker_spawned = %v", p)
	}
}

// Failovers in a row are counted on when an account is used again.
func TestRuntimeImage_QuotaBackKeepsFailoverCount(t *testing.T) {
	f := waitForImageWithoutQuota(t)
	for i := 1; i < maxRoutingFailovers; i++ {
		f.wantImageWait(t, i-1, "or:opus")
		f.recheckImage()
		f.die("wi_a", domain.WorkerExitLimitReached)
	}
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || q.WaitingFor != domain.SpawnWaitBudget || !strings.Contains(q.LastError, "8 times in a row") {
		t.Fatalf("queued = %+v, %v", q, err)
	}

	// The wait for quota ends the row.
	f.recheckImage()
	if p := spawnedPayload(t, f.store, "wi_a"); p["candidate_id"] != "or:opus" || p["readmitted_candidates"] != nil {
		t.Errorf("worker_spawned = %v", p)
	}
}

// A start that finds its account's quota back but no free slot keeps both.
func TestRuntimeImage_QuotaBackWithoutSlot(t *testing.T) {
	f := waitForImageWithoutQuota(t)
	f.ll.limit = 0
	f.recheckImage()
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || q.WaitingFor != domain.SpawnWaitSlot || len(q.ExcludedCandidates) != 0 || q.ReadmittedCandidates != 1 {
		t.Fatalf("queued = %+v, %v", q, err)
	}
}
