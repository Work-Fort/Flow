// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/allot"
)

// hiveCandidates is a Hive answer with fields Flow does not know, which must
// reach Allot and the worker unchanged.
const hiveCandidates = `{"agent_id":"agt_1","canonical_model":"opus","strategy":"drain_soonest_reset","candidates":[
 {"id":"claude-a:opus","tier":"subscription","credential_source":"auth_share","allot":{"provider":"anthropic","account":"claude-a","group":"max"},"profile":{"account":"claude-a","account_kind":"subscription","runtime":"claude-acp","harness":"claude","provider":"anthropic","model":"opus","credential_ref":"workfort-auth-claude","settings":{"effort":"high"},"future_profile_field":"keep"},"future_field":"keep-me"},
 {"id":"claude-b:opus","tier":"subscription","credential_source":"auth_share","allot":{"provider":"anthropic","account":"claude-b","group":"max"},"profile":{"account":"claude-b","runtime":"claude-acp","provider":"anthropic","model":"opus","credential_ref":"workfort-auth-claude-b"}},
 {"id":"or:opus","tier":"overflow","credential_source":"secret","allot":{"provider":"openrouter","account":"or","group":"payg"},"profile":{"account":"or","runtime":"native","provider":"openrouter","model":"anthropic/claude-opus","base_url":"https://or.example","credential_ref":"openrouter-key"}}]}`

type fakeResolver struct {
	mu   sync.Mutex
	set  string // JSON answer
	err  error
	reqs []domain.CandidateRequest
}

func (r *fakeResolver) ResolveCandidates(_ context.Context, req domain.CandidateRequest) (*domain.CandidateSet, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req)
	if r.err != nil {
		return nil, r.err
	}
	var out domain.CandidateSet
	if err := json.Unmarshal([]byte(r.set), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

type fakeSelector struct {
	mu     sync.Mutex
	answer func(req domain.QuotaSelectRequest) (string, error) // JSON answer
	bodies []string                                            // requests as sent on the wire
}

func (s *fakeSelector) Select(_ context.Context, req domain.QuotaSelectRequest) (*domain.QuotaSelection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	s.bodies = append(s.bodies, string(b))
	raw, err := s.answer(req)
	if err != nil {
		return nil, err
	}
	return allot.DecodeSelection([]byte(raw))
}

// offered returns the candidate IDs of the latest request.
func (s *fakeSelector) offered(t *testing.T) []string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.bodies) == 0 {
		t.Fatal("Allot was not asked")
	}
	var req struct {
		Candidates []struct {
			ID string `json:"id"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(s.bodies[len(s.bodies)-1]), &req); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range req.Candidates {
		ids = append(ids, c.ID)
	}
	return ids
}

// selectFirstOffered allows the first candidate offered.
func selectFirstOffered(req domain.QuotaSelectRequest) (string, error) {
	return fmt.Sprintf(`{"allow":true,"selected":{"id":%q},"verdict":"ok","fresh":true,"stale":false,"reason":"headroom","ranked":[]}`, req.Candidates[0].ID), nil
}

func selectID(id string) func(domain.QuotaSelectRequest) (string, error) {
	return func(domain.QuotaSelectRequest) (string, error) {
		return fmt.Sprintf(`{"allow":true,"selected":{"id":%q},"verdict":"ok","fresh":true,"stale":false,"reason":"most headroom"}`, id), nil
	}
}

// fakeImages is Hive's image map: "<runtime>/<tool set>" to image. The usual
// image "acp" has the tool set dev.
type fakeImages struct {
	images map[string]string
	err    error
	reqs   []string // runtime|tool_set|current_image
}

func newFakeImages() *fakeImages {
	return &fakeImages{images: map[string]string{"native/dev": "adjutant-native", "claude-acp/dev": "adjutant-acp", "native/video": "native-video"}}
}

func (r *fakeImages) ResolveRuntimeImage(_ context.Context, req *hivev1.ResolveRuntimeImageRequest) (*hivev1.RuntimeImage, error) {
	r.reqs = append(r.reqs, req.GetRuntime()+"|"+req.GetToolSet()+"|"+req.GetCurrentImage())
	if r.err != nil {
		return nil, r.err
	}
	set := req.GetToolSet()
	if req.GetCurrentImage() == "acp" {
		set = "dev"
	}
	img, ok := r.images[req.GetRuntime()+"/"+set]
	if !ok {
		return nil, fmt.Errorf("resolve: %w", domain.ErrNotFound)
	}
	return &hivev1.RuntimeImage{Runtime: req.GetRuntime(), ToolSet: set, Image: img}, nil
}

// projectStore binds every instance to project prj_1 (UpdateInstance keeps
// the project).
type projectStore struct{ domain.Store }

func (s projectStore) GetInstance(ctx context.Context, id string) (*domain.WorkflowInstance, error) {
	inst, err := s.Store.GetInstance(ctx, id)
	if err == nil {
		inst.ProjectID = "prj_1"
	}
	return inst, err
}

type routingFixture struct {
	*queueFixture
	hive   *fakeResolver
	allot  *fakeSelector
	images *fakeImages
}

// newRoutingFixture routes workers of ins_wk (repo flow) over hiveCandidates.
func newRoutingFixture(t *testing.T, runtimeCfg string) *routingFixture {
	t.Helper()
	lf := newLivenessFixture(t, runtimeCfg, `{"combine_repo":"flow"}`)
	f := &routingFixture{
		queueFixture: &queueFixture{livenessFixture: lf, clock: time.Now(), ll: &limitedLauncher{inspectingLauncher: lf.l, limit: 10, fail: map[string]error{}}},
		hive:         &fakeResolver{set: hiveCandidates},
		allot:        &fakeSelector{answer: selectFirstOffered},
		images:       newFakeImages(),
	}
	ctx := context.Background()
	if err := f.store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "voc"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateProject(ctx, &domain.Project{ID: "prj_1", Name: "flow-project", ChannelName: "#flow", VocabularyID: "voc"}); err != nil {
		t.Fatal(err)
	}
	f.store = projectStore{f.store}
	f.restartFlow(false)
	return f
}

func (f *routingFixture) restartFlow(async bool) {
	f.queueFixture.restartFlow(async)
	f.svc.workers.defaults = WorkerDefaults{Image: "acp", Shares: []string{"workfort-auth-claude", "tools"},
		Env:     map[string]string{"FLOW_URL": "http://flow"},
		Routing: &RoutingDefaults{Resolver: f.hive, Selector: f.allot, Images: f.images}}
}

// spawnedPayload returns the latest worker_spawned payload of an item.
func spawnedPayload(t *testing.T, store domain.Store, id string) map[string]any {
	t.Helper()
	evs, err := store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventWorkerSpawned)})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range slices.Backward(evs) {
		var p map[string]any
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p["work_item_id"] == id {
			return p
		}
	}
	t.Fatalf("no worker_spawned for %s", id)
	return nil
}

func candidateProfile(t *testing.T, id string) string {
	t.Helper()
	var set domain.CandidateSet
	if err := json.Unmarshal([]byte(hiveCandidates), &set); err != nil {
		t.Fatal(err)
	}
	for _, c := range set.Candidates {
		if c.ID == id {
			return string(c.ProfileJSON)
		}
	}
	t.Fatalf("no candidate %s", id)
	return ""
}

func TestRouting_AllotChoosesCandidate(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.allot.answer = selectID("claude-b:opus")
	f.startWith(t, "wi_a", domain.PriorityHigh, `{"combine_repo":"flow","agent_model":"opus-4"}`)

	if len(f.hive.reqs) != 1 || f.hive.reqs[0] != (domain.CandidateRequest{Agent: "flow-dev", Model: "opus-4"}) {
		t.Fatalf("hive requests = %+v", f.hive.reqs)
	}
	body := f.allot.bodies[0]
	for _, want := range []string{`"project":"flow-project"`, `"priority":"high"`, `"strategy":"drain_soonest_reset"`,
		`"future_field":"keep-me"`, `"future_profile_field":"keep"`, `"allot":{"provider":"anthropic","account":"claude-a","group":"max"}`, `"tier":"overflow"`} {
		if !strings.Contains(body, want) {
			t.Errorf("allot request lacks %s: %s", want, body)
		}
	}
	if strings.Contains(body, "avoid_cold_start") {
		t.Errorf("unset avoid_cold_start was sent: %s", body)
	}

	s := f.spec(t, "wi_a")
	if got, want := s.Env[envDispatchProfile], candidateProfile(t, "claude-b:opus"); got != want {
		t.Errorf("dispatch profile = %s, want %s", got, want)
	}
	if _, ok := s.Env[envACPMode]; ok || s.Env[envAllotAccount] != "claude-b" || s.Env["FLOW_URL"] != "http://flow" || s.Env["FLOW_WORK_ITEM_ID"] != "wi_a" {
		t.Errorf("env = %v", s.Env)
	}
	if !slices.Equal(s.Shares, []string{"tools", "workfort-auth-claude-b"}) || s.Image != "adjutant-acp" {
		t.Errorf("shares = %v, image = %s", s.Shares, s.Image)
	}

	p := spawnedPayload(t, f.store, "wi_a")
	want := map[string]any{"candidate_id": "claude-b:opus", "provider": "anthropic", "account": "claude-b", "group": "max",
		"model": "opus", "runtime": "claude-acp", "tier": "subscription", "strategy": "drain_soonest_reset",
		"verdict": "ok", "fresh": true, "stale": false, "reason": "most headroom"}
	for k, v := range want {
		if p[k] != v {
			t.Errorf("worker_spawned %s = %v, want %v", k, p[k], v)
		}
	}
	if _, ok := p["excluded_candidates"]; ok {
		t.Errorf("worker_spawned = %v", p)
	}
}

func TestRouting_AvoidColdStartIsForwarded(t *testing.T) {
	f := newRoutingFixture(t, `{"routing_agent":"custom-agent"}`)
	f.hive.set = strings.Replace(hiveCandidates, `"strategy":"drain_soonest_reset",`, `"strategy":"spread","avoid_cold_start":false,`, 1)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if f.hive.reqs[0].Agent != "custom-agent" || f.hive.reqs[0].Model != "" {
		t.Errorf("hive request = %+v", f.hive.reqs[0])
	}
	if body := f.allot.bodies[0]; !strings.Contains(body, `"avoid_cold_start":false`) || !strings.Contains(body, `"priority":"normal"`) {
		t.Errorf("allot request = %s", body)
	}
}

func TestRouting_AgentPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, want string
	}{
		{"routing_agent over single worker_identity", `{"routing_agent":"custom-agent","worker_identity":["shared-dev"]}`, "custom-agent"},
		{"single worker_identity over repo-dev", `{"worker_identity":["shared-dev"]}`, "shared-dev"},
		{"single worker_identity as string", `{"worker_identity":" shared-dev "}`, "shared-dev"},
		{"multiple worker_identity fall back to repo-dev", `{"worker_identity":["a-dev","b-dev"]}`, "flow-dev"},
		{"routing_agent over multiple worker_identity", `{"routing_agent":"custom-agent","worker_identity":["a-dev","b-dev"]}`, "custom-agent"},
		{"blank worker_identity falls back to repo-dev", `{"worker_identity":[" "]}`, "flow-dev"},
		{"unset worker_identity falls back to repo-dev", `{}`, "flow-dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRoutingFixture(t, tc.cfg)
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			if len(f.hive.reqs) != 1 || f.hive.reqs[0].Agent != tc.want {
				t.Errorf("hive requests = %+v, want agent %q", f.hive.reqs, tc.want)
			}
		})
	}
}

func TestRouting_OverflowSecretCandidate(t *testing.T) {
	f := newRoutingFixture(t, `{"tool_set":"video"}`)
	f.allot.answer = selectID("or:opus")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	s := f.spec(t, "wi_a")
	if !slices.Equal(s.Shares, []string{"tools"}) || s.Image != "native-video" || s.Env[envAllotAccount] != "or" {
		t.Errorf("shares = %v, image = %s, env = %v", s.Shares, s.Image, s.Env)
	}
	if p := spawnedPayload(t, f.store, "wi_a"); p["tier"] != "overflow" || p["candidate_id"] != "or:opus" {
		t.Errorf("worker_spawned = %v", p)
	}

	// A declared share for the secret's credential_ref is mounted.
	g := newRoutingFixture(t, `{"credential_source_shares":{"openrouter-key":"or-secret-share"},"routing_shares":["tools2"]}`)
	g.allot.answer = selectID("or:opus")
	g.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := g.spec(t, "wi_a"); !slices.Equal(s.Shares, []string{"tools2", "or-secret-share"}) || s.Image != "adjutant-native" {
		t.Errorf("shares = %v, image = %s", s.Shares, s.Image)
	}
}

// ownResources makes f's launcher check shares and drives. Its instance ins_wk
// owns the comma-separated resources, and another project owns those that start
// with "!".
func (f *routingFixture) ownResources(t *testing.T, resources string) {
	t.Helper()
	f.svc.workers.limitsResources = true
	for _, name := range strings.Split(resources, ",") {
		owner := domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerInstance, ID: "ins_wk"}
		if other, ok := strings.CutPrefix(name, "!"); ok {
			name, owner = other, domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerProject, ID: "prj_other"}
		}
		ref, err := domain.ParseWorkerResourceRef(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.PutWorkerResource(context.Background(), &domain.WorkerResource{WorkerResourceRef: ref, Owners: []domain.WorkerResourceOwner{owner}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRouting_RefusedCredentialShareIsSkipped(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.ownResources(t, "!share:workfort-auth-claude,share:workfort-auth-claude-b")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", f.allot.offered(t), "claude-b:opus", "or:opus")
	if s := f.spec(t, "wi_a"); s.Env[envAllotAccount] != "claude-b" {
		t.Errorf("env = %v", s.Env)
	}
}

func TestRouting_AllotFailsOpen(t *testing.T) {
	for name, setup := range map[string]func(f *routingFixture){
		"error": func(f *routingFixture) {
			f.allot.answer = func(domain.QuotaSelectRequest) (string, error) { return "", domain.ErrRuntimeUnavailable }
		},
		"unconfigured":   func(f *routingFixture) { f.svc.workers.defaults.Routing.Selector = nil },
		"unknown choice": func(f *routingFixture) { f.allot.answer = selectID("nope") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoutingFixture(t, `{}`)
			setup(f)
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			s := f.spec(t, "wi_a")
			if s.Env[envAllotAccount] != "claude-a" || !slices.Equal(s.Shares, []string{"tools", "workfort-auth-claude"}) ||
				s.Env[envDispatchProfile] != candidateProfile(t, "claude-a:opus") {
				t.Errorf("spec = %+v", s)
			}
			if p := spawnedPayload(t, f.store, "wi_a"); p["verdict"] != domain.VerdictFailOpen || p["candidate_id"] != "claude-a:opus" || p["reason"] == "" {
				t.Errorf("worker_spawned = %v", p)
			}
		})
	}
}

func TestRouting_BudgetWaitParksUntilReset(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	resets := f.clock.Add(time.Hour).UTC().Truncate(time.Second)
	f.allot.answer = func(domain.QuotaSelectRequest) (string, error) {
		return fmt.Sprintf(`{"allow":false,"selected":null,"verdict":"exhausted","reason":"weekly limit reached","resetsAt":%d}`, resets.UnixMilli()), nil
	}
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "attempts", f.ll.attempts)
	info := f.info(t, "wi_a")
	if info.State != WorkerStateWaitingBudget || info.SpawnQueue == nil || info.SpawnQueue.NextRetryAt == nil ||
		!info.SpawnQueue.NextRetryAt.Equal(resets) || !strings.Contains(info.SpawnQueue.LastError, "weekly limit reached") {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	msgs := f.noticesFor("wi_a")
	if len(msgs) != 1 || !strings.Contains(msgs[0], "weekly limit reached") || !strings.Contains(msgs[0], resets.Format(time.RFC3339)) {
		t.Fatalf("notices = %q", msgs)
	}

	// Other starts are not held back, and passes before the reset leave it alone.
	f.allot.answer = selectFirstOffered
	f.startWith(t, "wi_b", "", `{"combine_repo":"flow"}`)
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	wantIDs(t, "started", f.ll.started, "wi_b")
	if n := len(f.allot.bodies); n != 2 {
		t.Fatalf("allot asked %d times", n)
	}

	f.clock = resets.Add(time.Second)
	f.svc.retryQueuedSpawns(spawnWake{})
	wantIDs(t, "started", f.ll.started, "wi_b", "wi_a")
	wantIDs(t, "queue", f.queued(t))
	if s := f.info(t, "wi_a").State; s != domain.WorkerStateRunning {
		t.Errorf("wi_a is %s", s)
	}
	if len(f.noticesFor("wi_a")) != 1 {
		t.Errorf("notices = %q", f.noticesFor("wi_a"))
	}
}

func TestRouting_BudgetWaitWithoutResetUsesFallback(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.allot.answer = func(domain.QuotaSelectRequest) (string, error) {
		return `{"allow":true,"selected":null,"reason":"all stale","resetsAt":978307200000}`, nil
	}
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil {
		t.Fatal(err)
	}
	if want := f.clock.Add(budgetRetryFallback); q.WaitingFor != domain.SpawnWaitBudget || !q.NextRetryAt.Equal(want.UTC()) {
		t.Errorf("queued = %+v, want retry at %v", q, want)
	}
}

func TestRouting_LimitReachedFailsOver(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := f.spec(t, "wi_a"); s.Env[envAllotAccount] != "claude-a" || s.KeepWorkspace {
		t.Fatalf("first spec = %+v", s)
	}

	f.die("wi_a", domain.WorkerExitLimitReached)
	firstBack := f.clock.Add(accountCooldown).UTC()
	wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1")
	wantIDs(t, "offered", f.allot.offered(t), "claude-b:opus", "or:opus")
	s := f.spec(t, "wi_a")
	if s.Env[envAllotAccount] != "claude-b" || !s.KeepWorkspace || !slices.Equal(s.Shares, []string{"tools", "workfort-auth-claude-b"}) {
		t.Fatalf("failover spec = %+v", s)
	}
	p := spawnedPayload(t, f.store, "wi_a")
	if p["candidate_id"] != "claude-b:opus" || fmt.Sprint(p["excluded_candidates"]) != "[claude-a:opus]" {
		t.Errorf("worker_spawned = %v", p)
	}
	if d := f.deathPayload(t, domain.AuditEventWorkerExited); d.ExhaustedCandidate != "claude-a:opus" || *d.ExitCode != domain.WorkerExitLimitReached {
		t.Errorf("worker_exited = %+v", d)
	}
	msgs := f.noticesFor("wi_a")
	if len(msgs) != 1 || !strings.Contains(msgs[0], "claude-a") || !strings.Contains(msgs[0], "workspace is kept") {
		t.Errorf("notices = %q", msgs)
	}

	// The exclusions add up, and survive a restart of Flow.
	f.restartFlow(false)
	f.die("wi_a", domain.WorkerExitLimitReached)
	wantIDs(t, "offered", f.allot.offered(t), "or:opus")
	if s := f.spec(t, "wi_a"); s.Env[envAllotAccount] != "or" || !s.KeepWorkspace {
		t.Fatalf("second failover spec = %+v", s)
	}

	// With every candidate used up the item waits, then tries them all again.
	f.die("wi_a", domain.WorkerExitLimitReached)
	info := f.info(t, "wi_a")
	if info.State != WorkerStateWaitingBudget || !strings.Contains(info.SpawnQueue.LastError, "used up its quota") {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || !q.KeepWorkspace || len(q.ExcludedCandidates) != 3 || !q.NextRetryAt.Equal(firstBack) {
		t.Fatalf("queued = %+v, %v", q, err)
	}
	asked := len(f.allot.bodies)
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if len(f.allot.bodies) != asked {
		t.Fatal("a budget wait was retried before it was due")
	}
	f.clock = q.NextRetryAt.Add(time.Second)
	f.svc.retryQueuedSpawns(spawnWake{})
	wantIDs(t, "offered", f.allot.offered(t), "claude-a:opus", "claude-b:opus", "or:opus")
	if s := f.spec(t, "wi_a"); s.Env[envAllotAccount] != "claude-a" || !s.KeepWorkspace {
		t.Fatalf("after the reset spec = %+v", s)
	}
	if p := spawnedPayload(t, f.store, "wi_a"); p["excluded_candidates"] != nil {
		t.Errorf("worker_spawned = %v", p)
	}
	n := auditTypes(t, f.store, "ins_wk")
	if n[domain.AuditEventWorkerExited] != 3 || n[domain.AuditEventWorkerSpawnFailed] != 0 || n[domain.AuditEventWorkerSpawned] != 4 {
		t.Errorf("audits = %v", n)
	}
}

func TestRouting_FailoverCap(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	var cands []string
	for i := range maxRoutingFailovers + 2 {
		cands = append(cands, fmt.Sprintf(`{"id":"acct-%d:m","tier":"subscription","credential_source":"secret","allot":{"provider":"p","account":"acct-%d","group":"g"},"profile":{"runtime":"native","model":"m"}}`, i, i))
	}
	f.hive.set = `{"strategy":"s","candidates":[` + strings.Join(cands, ",") + `]}`
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	for range maxRoutingFailovers {
		f.die("wi_a", domain.WorkerExitLimitReached)
	}
	info := f.info(t, "wi_a")
	if info.State != WorkerStateWaitingBudget || !strings.Contains(info.SpawnQueue.LastError, "in a row") {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	if n := len(f.ll.started); n != maxRoutingFailovers {
		t.Errorf("started %d workers, want %d", n, maxRoutingFailovers)
	}
}

func TestRouting_StripsExplicitACPModePin(t *testing.T) {
	f := newRoutingFixture(t, `{"env":{"ADJUTANT_ACP_MODE":"instance-pin"}}`)
	f.svc.workers.defaults.Env[envACPMode] = "daemon-pin"
	f.allot.answer = selectID("claude-b:opus")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)

	s := f.spec(t, "wi_a")
	if v, ok := s.Env[envACPMode]; ok {
		t.Errorf("%s = %q survived routing", envACPMode, v)
	}
	if got, want := s.Env[envDispatchProfile], candidateProfile(t, "claude-b:opus"); got != want {
		t.Errorf("dispatch profile = %s, want %s", got, want)
	}
	if s.Env[envAllotAccount] != "claude-b" || s.Image != "adjutant-acp" {
		t.Errorf("allot account = %q, image = %s", s.Env[envAllotAccount], s.Image)
	}
	if _, ok := s.Env["HIVE_PROJECT"]; ok {
		t.Errorf("HIVE_PROJECT set: %v", s.Env)
	}
}

func TestRouting_BackwardCompatible(t *testing.T) {
	check := func(t *testing.T, f *routingFixture) {
		t.Helper()
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		s := f.spec(t, "wi_a")
		for _, k := range []string{envACPMode, envDispatchProfile, envAllotAccount, "HIVE_PROJECT"} {
			if v, ok := s.Env[k]; ok {
				t.Errorf("env[%s] = %q, want unset", k, v)
			}
		}
		if s.Env["FLOW_WORK_ITEM_ID"] != "wi_a" || !slices.Equal(s.Shares, []string{"workfort-auth-claude", "tools"}) || s.Image != "acp" || s.Routing != nil {
			t.Errorf("spec = %+v", s)
		}
		if p := spawnedPayload(t, f.store, "wi_a"); p["candidate_id"] != nil {
			t.Errorf("worker_spawned = %v", p)
		}
	}
	t.Run("not configured", func(t *testing.T) {
		f := newRoutingFixture(t, `{}`)
		f.svc.workers.defaults.Routing = nil
		check(t, f)
		if len(f.hive.reqs) != 0 {
			t.Error("hive was asked")
		}
	})
	t.Run("instance opts out", func(t *testing.T) {
		f := newRoutingFixture(t, `{"routing":false}`)
		check(t, f)
		if len(f.hive.reqs) != 0 {
			t.Error("hive was asked")
		}
	})
	t.Run("unknown agent", func(t *testing.T) {
		f := newRoutingFixture(t, `{}`)
		f.hive.err = fmt.Errorf("%w: no agent", domain.ErrNotFound)
		check(t, f)
	})
	t.Run("exit 80 without routing", func(t *testing.T) {
		f := newRoutingFixture(t, `{}`)
		f.svc.workers.defaults.Routing = nil
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		f.die("wi_a", domain.WorkerExitLimitReached)
		msgs := f.noticesFor("wi_a")
		if len(msgs) != 1 || !strings.Contains(msgs[0], "exit code 80: the account's rate limit or quota is used up") {
			t.Errorf("notices = %q", msgs)
		}
		wantIDs(t, "removals", f.l.teardowns, "wi_a@http://n1")
	})
}

func TestRouting_LocalProvidersUntouched(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	hive := &fakeResolver{set: hiveCandidates}
	f.svc.workers.defaults.Routing = &RoutingDefaults{Resolver: hive}
	f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.startWith(t, "wi_a", "", `{"agent_model":"m2"}`)
	if len(hive.reqs) != 0 {
		t.Errorf("hive was asked in local mode: %+v", hive.reqs)
	}
	if s := f.spec(t, "wi_a"); s.AgentProvider != "work" || s.Env["ADJUTANT_NATIVE_MODEL"] != "m2" || s.Routing != nil {
		t.Errorf("spec = %+v", s)
	}
}

func TestRouting_HiveOutageRetries(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.hive.err = fmt.Errorf("%w: hive: connection refused", domain.ErrRuntimeUnavailable)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || q.Attempts != 1 || !strings.Contains(q.LastError, "connection refused") {
		t.Fatalf("queued = %+v, %v", q, err)
	}
	f.clock = q.NextRetryAt.Add(time.Second)
	f.svc.retryQueuedSpawns(spawnWake{})
	if q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a"); err != nil || q.Attempts != 2 {
		t.Fatalf("still unreachable: queued = %+v, %v", q, err)
	}
	f.hive.err = nil
	f.clock = f.clock.Add(time.Hour)
	f.svc.retryQueuedSpawns(spawnWake{})
	wantIDs(t, "started", f.ll.started, "wi_a")
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventWorkerSpawnFailed] != 0 {
		t.Errorf("audits = %v", n)
	}
}

func TestRouting_NoCandidatesFails(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	f.hive.set = `{"strategy":"s","candidates":[]}`
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	info := f.info(t, "wi_a")
	if info.State != "spawn_failed" || !strings.Contains(info.LastSpawnError, "no routing candidate") {
		t.Errorf("info = %+v", info)
	}
}

func TestRouting_DaemonRoutingShares(t *testing.T) {
	for name, tc := range map[string]struct {
		instance string
		daemon   []string
		want     []string
	}{
		// claude-a wins (Allot unconfigured): its credential share is appended.
		"no default":       {`{}`, nil, []string{"tools", "workfort-auth-claude"}},
		"daemon default":   {`{}`, []string{"workfort-tools", "workfort-auth-claude-b"}, []string{"workfort-tools", "workfort-auth-claude"}},
		"daemon empty":     {`{}`, []string{}, []string{"workfort-auth-claude"}},
		"instance wins":    {`{"routing_shares":["inst"]}`, []string{"workfort-tools"}, []string{"inst", "workfort-auth-claude"}},
		"instance empty":   {`{"routing_shares":[]}`, []string{"workfort-tools"}, []string{"workfort-auth-claude"}},
		"instance shares":  {`{"shares":["own"]}`, nil, []string{"own", "workfort-auth-claude"}},
		"default over own": {`{"shares":["own"]}`, []string{"workfort-tools"}, []string{"workfort-tools", "workfort-auth-claude"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoutingFixture(t, tc.instance)
			f.svc.workers.defaults.Routing.Selector = nil
			f.svc.workers.defaults.RoutingShares = tc.daemon
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, tc.want) {
				t.Errorf("shares = %v, want %v", s.Shares, tc.want)
			}
		})
	}
}

func TestRouting_DaemonCredentialSourceShares(t *testing.T) {
	for name, tc := range map[string]struct {
		instance string
		want     []string
	}{
		"daemon default":      {`{}`, []string{"tools", "daemon-or-share"}},
		"instance overrides":  {`{"credential_source_shares":{"openrouter-key":"inst-or-share"}}`, []string{"tools", "inst-or-share"}},
		"instance suppresses": {`{"credential_source_shares":{"openrouter-key":""}}`, []string{"tools"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoutingFixture(t, tc.instance)
			f.svc.workers.defaults.CredentialSourceShares = map[string]string{"openrouter-key": "daemon-or-share"}
			f.allot.answer = selectID("or:opus")
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, tc.want) {
				t.Errorf("shares = %v, want %v", s.Shares, tc.want)
			}
		})
	}

	// A daemon default share for another candidate is not mounted for the
	// winner, and an empty daemon entry suppresses an auth_share's own share.
	f := newRoutingFixture(t, `{}`)
	f.svc.workers.defaults.CredentialSourceShares = map[string]string{"workfort-auth-claude-b": "", "openrouter-key": "or-share"}
	f.allot.answer = selectID("claude-b:opus")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, []string{"tools"}) {
		t.Errorf("shares = %v", s.Shares)
	}
}

func TestRouting_DaemonCredentialSourceSharesFilterCandidates(t *testing.T) {
	f := newRoutingFixture(t, `{}`)
	const own = "share:workfort-auth-claude-b,share:inst-or-share,!share:daemon-or-share"
	f.ownResources(t, own)
	f.svc.workers.defaults.CredentialSourceShares = map[string]string{"openrouter-key": "daemon-or-share"}
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", f.allot.offered(t), "claude-a:opus", "claude-b:opus")

	// The instance's entry wins over the daemon's for the check too.
	g := newRoutingFixture(t, `{"credential_source_shares":{"openrouter-key":"inst-or-share"}}`)
	g.ownResources(t, own)
	g.svc.workers.defaults.CredentialSourceShares = map[string]string{"openrouter-key": "daemon-or-share"}
	g.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", g.allot.offered(t), "claude-a:opus", "claude-b:opus", "or:opus")
}
