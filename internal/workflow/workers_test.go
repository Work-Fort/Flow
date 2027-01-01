// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

type fakeLauncher struct {
	mu        sync.Mutex
	spawns    []domain.WorkerSpec
	teardowns []string // "<item>@<node>"
	spawnErr  error
	place     domain.WorkerPlacement // of the workers it starts
	// teardownErrs are returned by successive teardowns, then nil.
	teardownErrs []error
	// noSecretFiles: the runtime can't deliver secret files. refuseSecretFiles:
	// it refuses the starts that have some, after BeforeStart. running: it finds
	// the worker running already.
	noSecretFiles, refuseSecretFiles, running bool
}

func (f *fakeLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spawns = append(f.spawns, spec)
	if f.spawnErr != nil {
		return domain.WorkerHandle{}, f.spawnErr
	}
	if !f.running {
		spec.WillStart(ctx, f.place)
	}
	if f.refuseSecretFiles && len(spec.SecretFiles) > 0 {
		return domain.WorkerHandle{}, &domain.WorkerSpawnError{Clones: []domain.SecretsClone{{Drive: "first"}}, Err: domain.ErrSecretFilesRefused}
	}
	return domain.WorkerHandle{VMName: "worker-" + spec.WorkItemID, VMID: "vm-1", Node: "http://n1"}, nil
}

func (f *fakeLauncher) DeliversSecretFiles() bool { return !f.noSecretFiles }

func (f *fakeLauncher) TeardownWorker(_ context.Context, itemID, node string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.teardowns = append(f.teardowns, itemID+"@"+node)
	if len(f.teardownErrs) > 0 {
		err := f.teardownErrs[0]
		f.teardownErrs = f.teardownErrs[1:]
		return err
	}
	return nil
}

type workerFixture struct {
	store    domain.Store
	svc      *Service
	launcher *fakeLauncher
	combine  *fakeComparer
	forges   *domain.ForgeRegistry
}

// fakeComparer is a Combine that only compares branches.
type fakeComparer struct {
	domain.GitForge
	res   domain.BranchComparison
	err   error
	calls []string          // "<repo>:<base>...<branch>"
	tips  map[string]string // "<repo>:<branch>" -> commit
	// contains lists the commits "<repo>:<branch>" holds besides its tip.
	contains map[string][]string
	// changes and changesErr answer ListBranchChanges; changeCalls are its
	// calls, "<repo>:<base>...<head>".
	changes     domain.BranchChanges
	changesErr  error
	changeCalls []string
}

func (f *fakeComparer) ListBranchChanges(_ context.Context, repo, base, head string) (*domain.BranchChanges, error) {
	f.changeCalls = append(f.changeCalls, repo+":"+base+"..."+head)
	if f.changesErr != nil {
		return nil, f.changesErr
	}
	return &f.changes, nil
}

func (f *fakeComparer) Name() string { return "combine" }

func (f *fakeComparer) CompareBranch(_ context.Context, repo, branch, base string) (*domain.BranchComparison, error) {
	f.calls = append(f.calls, repo+":"+base+"..."+branch)
	if f.err != nil {
		return nil, f.err
	}
	res := f.res
	res.Tip = f.tips[repo+":"+branch]
	return &res, nil
}

func (f *fakeComparer) BranchTip(_ context.Context, repo, branch string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	tip, ok := f.tips[repo+":"+branch]
	if !ok {
		return "", domain.ErrNotFound
	}
	return tip, nil
}

func (f *fakeComparer) BranchContains(_ context.Context, repo, branch, commit string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return slices.Contains(f.contains[repo+":"+branch], commit), nil
}

// newWorkerFixture has an item whose branch has commits in Combine, unless
// fields or the returned combine fake say otherwise.
func newWorkerFixture(t *testing.T, runtimeCfg string, fields string, async bool) *workerFixture {
	t.Helper()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return newWorkerFixtureOn(t, store, runtimeCfg, fields, async)
}

// newWorkerFixtureOn is newWorkerFixture on an empty store.
func newWorkerFixtureOn(t *testing.T, store domain.Store, runtimeCfg string, fields string, async bool) *workerFixture {
	t.Helper()
	ctx := context.Background()
	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	inst := &domain.WorkflowInstance{
		ID: "ins_wk", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "team_1", Name: "sdlc",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_wk_comb", InstanceID: "ins_wk", AdapterType: "combine", Config: json.RawMessage(`{"repo":"org/fallback"}`)},
		},
	}
	if runtimeCfg != "" {
		inst.IntegrationConfigs = append(inst.IntegrationConfigs,
			domain.IntegrationConfig{ID: "ic_wk_rt", InstanceID: "ins_wk", AdapterType: RuntimeAdapterType, Config: json.RawMessage(runtimeCfg)})
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	wi := &domain.WorkItem{ID: "wi_wk", InstanceID: "ins_wk", Title: "X", CurrentStepID: "stp_df_triage", Fields: withBranch(t, fields)}
	if err := store.CreateWorkItem(ctx, wi); err != nil {
		t.Fatal(err)
	}
	l := &fakeLauncher{}
	comb := &fakeComparer{res: domain.BranchComparison{BranchExists: true, BaseExists: true, HasNewCommits: true}}
	forges := domain.NewForgeRegistry()
	forges.Register(comb)
	svc := New(store, nil, evaluators.New()).WithForges(forges).WithWorkers(l, WorkerDefaults{
		Image:  "localhost/adjutant-acp-dev:v0.9.0",
		Shares: []string{"workfort-auth-claude"},
		Env:    map[string]string{"DAEMON_DEFAULT": "1"},

		WorkerSizing: domain.WorkerSizing{Cores: 2, MemoryGiB: 4, MaxDurationSec: 7200},
	})
	svc.workers.sync = !async
	return &workerFixture{store: store, svc: svc, launcher: l, combine: comb, forges: forges}
}

func withBranch(t *testing.T, fields string) json.RawMessage {
	t.Helper()
	m := map[string]any{"combine_branch": "feat/x"}
	if err := json.Unmarshal([]byte(fields), &m); err != nil {
		t.Fatal(err)
	}
	return mustMarshalJSON(m)
}

func (f *workerFixture) transition(t *testing.T, trID string) {
	t.Helper()
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: "wi_wk", TransitionID: trID, ActorAgentID: "a"}); err != nil {
		t.Fatalf("transition %s: %v", trID, err)
	}
}

func (f *workerFixture) reject(t *testing.T) {
	t.Helper()
	if _, err := f.svc.RejectItem(context.Background(), RejectRequest{WorkItemID: "wi_wk", AgentID: "reviewer", Comment: "rework"}); err != nil {
		t.Fatalf("reject: %v", err)
	}
}

func TestWorkers_SpawnOnStartTeardownOnReview(t *testing.T) {
	f := newWorkerFixture(t, `{"node_url":"http://n1","env":{"EXTRA":"x"}}`, `{"combine_repo":"flow"}`, false)

	f.transition(t, "trn_df_start")
	if len(f.launcher.spawns) != 1 {
		t.Fatalf("spawns = %d, want 1", len(f.launcher.spawns))
	}
	sp := f.launcher.spawns[0]
	if sp.MasterDrive != "flow-state" || sp.SecretsDrive != "flow-secrets" {
		t.Fatalf("drives = %q/%q, want flow-state/flow-secrets", sp.MasterDrive, sp.SecretsDrive)
	}
	if !sp.AllowLiveMaster {
		t.Fatalf("allow_live_master must default to true")
	}
	if sp.NodeURL != "http://n1" || sp.Image != "localhost/adjutant-acp-dev:v0.9.0" {
		t.Fatalf("node/image = %q/%q", sp.NodeURL, sp.Image)
	}
	if len(sp.Shares) != 1 || sp.Shares[0] != "workfort-auth-claude" {
		t.Fatalf("shares = %v", sp.Shares)
	}
	wantEnv := map[string]string{
		"ADJUTANT_SHARKFIN_HANDLE": "",
		"DAEMON_DEFAULT":           "1", "EXTRA": "x",
		"FLOW_WORK_ITEM_ID": "wi_wk", "FLOW_INSTANCE_ID": "ins_wk",
	}
	for k, v := range wantEnv {
		got, ok := sp.Env[k]
		if !ok || got != v {
			t.Fatalf("env[%s] = %q (present=%v), want %q", k, got, ok, v)
		}
	}
	// Runtime/model defaults come from Hive provisioning, not a Flow pin.
	for _, k := range []string{"ADJUTANT_ACP_MODE", "HIVE_PROJECT"} {
		if v, ok := sp.Env[k]; ok {
			t.Fatalf("env[%s] = %q, want unset", k, v)
		}
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawned]; n != 1 {
		t.Fatalf("worker_spawned audits = %d, want 1", n)
	}

	f.transition(t, "trn_df_review")
	if len(f.launcher.teardowns) != 1 || f.launcher.teardowns[0] != "wi_wk@http://n1" {
		t.Fatalf("teardowns = %v, want [wi_wk@http://n1]", f.launcher.teardowns)
	}
	// local_review -> publish_gate stays outside worker steps: no-op.
	f.transition(t, "trn_df_gate")
	if len(f.launcher.spawns) != 1 || len(f.launcher.teardowns) != 1 {
		t.Fatalf("unexpected worker ops after gate: spawns=%d teardowns=%d", len(f.launcher.spawns), len(f.launcher.teardowns))
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerTornDown]; n != 1 {
		t.Fatalf("worker_torn_down audits = %d, want 1", n)
	}
}

func TestDefaultWorkerEnv_NoRuntimePin(t *testing.T) {
	env := DefaultWorkerEnv()
	if v, ok := env["ADJUTANT_SHARKFIN_HANDLE"]; !ok || v != "" {
		t.Errorf("ADJUTANT_SHARKFIN_HANDLE = %q (present=%v), want empty", v, ok)
	}
	for _, k := range []string{"ADJUTANT_ACP_MODE", "HIVE_PROJECT", "ADJUTANT_DISPATCH_PROFILE_JSON", "ALLOT_ACCOUNT"} {
		if v, ok := env[k]; ok {
			t.Errorf("%s = %q, want unset", k, v)
		}
	}
}

func TestWorkers_ExplicitACPModePassesThrough(t *testing.T) {
	f := newWorkerFixture(t, `{"env":{"ADJUTANT_ACP_MODE":"codex-acp"}}`, `{"combine_repo":"flow"}`, false)
	f.transition(t, "trn_df_start")
	if len(f.launcher.spawns) != 1 {
		t.Fatalf("spawns = %d, want 1", len(f.launcher.spawns))
	}
	env := f.launcher.spawns[0].Env
	if env["ADJUTANT_ACP_MODE"] != "codex-acp" || env["FLOW_WORK_ITEM_ID"] != "wi_wk" || env["FLOW_INSTANCE_ID"] != "ins_wk" {
		t.Fatalf("env = %v, want the instance ADJUTANT_ACP_MODE pin kept", env)
	}
	if _, ok := env["HIVE_PROJECT"]; ok {
		t.Fatalf("HIVE_PROJECT set: %v", env)
	}
}

func TestWorkers_ReworkRespawns(t *testing.T) {
	f := newWorkerFixture(t, `{}`, `{"combine_repo":"flow"}`, false)
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	f.transition(t, "trn_df_gate")
	f.reject(t) // publish_gate rejection -> in_progress
	if len(f.launcher.spawns) != 2 {
		t.Fatalf("spawns = %d, want 2 (start + rework)", len(f.launcher.spawns))
	}
}

func TestWorkers_DisabledWithoutRuntimeConfig(t *testing.T) {
	f := newWorkerFixture(t, "", `{"combine_repo":"flow"}`, false)
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	if len(f.launcher.spawns)+len(f.launcher.teardowns) != 0 {
		t.Fatalf("expected no worker ops, got spawns=%v teardowns=%v", f.launcher.spawns, f.launcher.teardowns)
	}
}

func TestWorkers_ExplicitDrivesAndRepoFallback(t *testing.T) {
	f := newWorkerFixture(t, `{"master_drive":"warm","secrets_drive":"keys","image":"img:2","shares":[],"allow_live_master":false}`, `{}`, false)
	f.transition(t, "trn_df_start")
	sp := f.launcher.spawns[0]
	if sp.AllowLiveMaster {
		t.Fatalf("allow_live_master=false not honoured")
	}
	if sp.MasterDrive != "warm" || sp.SecretsDrive != "keys" || sp.Image != "img:2" || len(sp.Shares) != 0 {
		t.Fatalf("spec overrides not applied: %+v", sp)
	}

	g := newWorkerFixture(t, `{}`, `{}`, false) // repo from combine instance config "org/fallback"
	g.transition(t, "trn_df_start")
	if sp := g.launcher.spawns[0]; sp.MasterDrive != "fallback-state" || sp.SecretsDrive != "fallback-secrets" {
		t.Fatalf("fallback drives = %q/%q", sp.MasterDrive, sp.SecretsDrive)
	}
}

func TestWorkers_SpawnFailureIsAuditedNotFatal(t *testing.T) {
	f := newWorkerFixture(t, `{}`, `{"combine_repo":"flow"}`, false)
	f.launcher.spawnErr = errors.New("nexus down")
	f.transition(t, "trn_df_start") // must still commit
	got, _ := f.store.GetWorkItem(context.Background(), "wi_wk")
	if got.CurrentStepID != "stp_df_in_progress" {
		t.Fatalf("step = %q, want stp_df_in_progress", got.CurrentStepID)
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawnFailed]; n != 1 {
		t.Fatalf("worker_spawn_failed audits = %d, want 1", n)
	}
}

// orderLauncher records op order and makes spawns slow, so a FIFO violation
// (teardown overtaking spawn) would show up as the wrong order.
type orderLauncher struct {
	mu    sync.Mutex
	order []string
}

func (o *orderLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	spec.WillStart(ctx, domain.WorkerPlacement{})
	time.Sleep(20 * time.Millisecond)
	o.mu.Lock()
	o.order = append(o.order, "spawn")
	o.mu.Unlock()
	return domain.WorkerHandle{VMName: "worker-" + spec.WorkItemID}, nil
}

func (o *orderLauncher) TeardownWorker(context.Context, string, string) error {
	o.mu.Lock()
	o.order = append(o.order, "teardown")
	o.mu.Unlock()
	return nil
}

func TestWorkers_AsyncOpsRunInOrderPerItem(t *testing.T) {
	f := newWorkerFixture(t, `{}`, `{"combine_repo":"flow"}`, true)
	ol := &orderLauncher{}
	f.svc.workers.launcher = ol
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	f.transition(t, "trn_df_gate")
	f.reject(t)
	f.transition(t, "trn_df_review")
	f.svc.WaitWorkers()
	want := []string{"spawn", "teardown", "spawn", "teardown"}
	if len(ol.order) != len(want) {
		t.Fatalf("order = %v, want %v", ol.order, want)
	}
	for i := range want {
		if ol.order[i] != want[i] {
			t.Fatalf("order = %v, want %v", ol.order, want)
		}
	}
	if len(f.svc.workers.tail) != 0 {
		t.Fatalf("queue tails not released: %d", len(f.svc.workers.tail))
	}
}

// Each sizing setting in the instance config overrides the daemon default on
// its own; unset settings keep the default.
func TestWorkerSpec_Sizing(t *testing.T) {
	f := newWorkerFixture(t, `{"memory_gib":6,"root_size":"10G","idle_timeout_sec":900}`, `{}`, false)
	inst, err := f.store.GetInstance(context.Background(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok := runtimeConfig(inst)
	if !ok {
		t.Fatal("runtime config not found")
	}
	got := f.svc.workerSpec(cfg, inst, &domain.WorkItem{ID: "wi_wk", InstanceID: "ins_wk"}, nil).WorkerSizing
	want := domain.WorkerSizing{Cores: 2, MemoryGiB: 6, RootSize: "10G", IdleTimeoutSec: 900, MaxDurationSec: 7200 + 420}
	if got != want {
		t.Fatalf("sizing = %+v, want %+v", got, want)
	}
}

// The instance network_id overrides the daemon default; without one the
// default applies.
func TestWorkerSpec_Network(t *testing.T) {
	for _, tc := range []struct{ cfg, daemon, want string }{
		{`{}`, "", ""},
		{`{}`, "workfort", "workfort"},
		{`{"network_id":"other"}`, "workfort", "other"},
		{`{"network_id":" "}`, "workfort", "workfort"},
	} {
		f := newWorkerFixture(t, tc.cfg, `{}`, false)
		f.svc.workers.defaults.NetworkID = tc.daemon
		inst, err := f.store.GetInstance(context.Background(), "ins_wk")
		if err != nil {
			t.Fatal(err)
		}
		cfg, ok := runtimeConfig(inst)
		if !ok {
			t.Fatal("runtime config not found")
		}
		got := f.svc.workerSpec(cfg, inst, &domain.WorkItem{ID: "wi_wk", InstanceID: "ins_wk"}, nil).NetworkID
		if got != tc.want {
			t.Errorf("cfg %s, daemon %q: network = %q, want %q", tc.cfg, tc.daemon, got, tc.want)
		}
	}
}

func (f *workerFixture) teardownRecord(t *testing.T) *domain.WorkerTeardown {
	t.Helper()
	rec, err := f.store.GetWorkerTeardown(context.Background(), "wi_wk")
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// failingFixture has left the worker steps with every teardown attempt failing
// until the launcher's error queue runs out.
func failingFixture(t *testing.T, errs ...error) *workerFixture {
	t.Helper()
	f := newWorkerFixture(t, `{}`, `{"combine_repo":"flow"}`, false)
	f.svc.workers.retryDelays = []time.Duration{time.Hour, time.Hour}
	f.launcher.teardownErrs = errs
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	return f
}

var errTransient = errors.New("nexus http 500")

func TestWorkers_TeardownIsReconciledAfterRestart(t *testing.T) {
	f := failingFixture(t, errTransient)
	rec := f.teardownRecord(t)
	if rec == nil || rec.Attempts != 1 || rec.Wedged || rec.LastError == "" {
		t.Fatalf("record = %+v", rec)
	}
	// Not due for an hour.
	f.svc.ReconcileWorkerTeardowns(context.Background(), false)
	if len(f.launcher.teardowns) != 1 {
		t.Fatalf("teardowns = %d, want 1", len(f.launcher.teardowns))
	}

	// A new service on the same store stands in for a restarted Flow.
	l := &fakeLauncher{}
	svc := New(f.store, nil, evaluators.New()).WithWorkers(l, WorkerDefaults{})
	svc.workers.sync = true
	svc.ReconcileWorkerTeardowns(context.Background(), true)
	if len(l.teardowns) != 1 || f.teardownRecord(t) != nil {
		t.Fatalf("teardowns = %v, record = %+v", l.teardowns, f.teardownRecord(t))
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerTornDown]; n != 1 {
		t.Fatalf("worker_torn_down audits = %d, want 1", n)
	}
}

func TestWorkers_TeardownWedges(t *testing.T) {
	invalid := fmt.Errorf("bad node: %w", domain.ErrValidation)
	for _, tc := range []struct {
		name     string
		errs     []error
		attempts int
	}{
		{"attempts exhausted", []error{errTransient, errTransient, errTransient}, 3},
		{"validation error", []error{invalid}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := failingFixture(t, tc.errs...)
			for range 5 {
				f.svc.ReconcileWorkerTeardowns(context.Background(), true)
			}
			rec := f.teardownRecord(t)
			if rec == nil || !rec.Wedged || rec.Attempts != tc.attempts || len(f.launcher.teardowns) != tc.attempts {
				t.Fatalf("record = %+v, teardowns = %d", rec, len(f.launcher.teardowns))
			}
			if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerTeardownWedged]; n != 1 {
				t.Fatalf("wedged audits = %d, want 1", n)
			}
		})
	}
}

func TestWorkers_ReworkWhileTeardownOutstanding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		errs   []error
		spawns int // including the first
	}{
		{"old worker removed, then respawned", []error{errTransient}, 2},
		{"blocked while teardown keeps failing", []error{errTransient, errTransient}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := failingFixture(t, tc.errs...)
			f.transition(t, "trn_df_gate")
			f.reject(t)

			if len(f.launcher.spawns) != tc.spawns || len(f.launcher.teardowns) != 2 {
				t.Fatalf("spawns = %d, teardowns = %d", len(f.launcher.spawns), len(f.launcher.teardowns))
			}
			blocked := tc.spawns == 1
			if (f.teardownRecord(t) != nil) != blocked {
				t.Fatalf("record = %+v, blocked = %v", f.teardownRecord(t), blocked)
			}
			want := 0
			if blocked {
				want = 1
			}
			if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawnFailed]; n != want {
				t.Fatalf("worker_spawn_failed audits = %d, want %d", n, want)
			}
		})
	}
}

// An older teardown finishing must not drop a newer request.
func TestWorkerTeardownStore_TokenGuard(t *testing.T) {
	f := newWorkerFixture(t, ``, `{}`, false)
	ctx := context.Background()
	rec := &domain.WorkerTeardown{WorkItemID: "wi_wk", InstanceID: "ins_wk", Token: "new", NextRetryAt: time.Now()}
	if err := f.store.PutWorkerTeardown(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeleteWorkerTeardown(ctx, "wi_wk", "old"); err != nil {
		t.Fatal(err)
	}
	stale := *rec
	stale.Token, stale.Wedged = "old", true
	if err := f.store.UpdateWorkerTeardown(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	if got := f.teardownRecord(t); got == nil || got.Wedged || got.Token != "new" {
		t.Fatalf("record = %+v", got)
	}
}

func TestWorkers_AllotHubURLDefaultAndOverride(t *testing.T) {
	for _, tc := range []struct {
		name, runtimeCfg, want string
	}{
		{"daemon default", `{"node_url":"http://n1"}`, "https://allot.example"},
		{"instance override", `{"node_url":"http://n1","env":{"ALLOT_HUB_URL":"https://other.example"}}`, "https://other.example"},
		{"instance clear", `{"node_url":"http://n1","env":{"ALLOT_HUB_URL":""}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkerFixture(t, tc.runtimeCfg, `{"combine_repo":"flow"}`, false)
			f.svc.workers.defaults.Env["ALLOT_HUB_URL"] = "https://allot.example"
			f.transition(t, "trn_df_start")
			if len(f.launcher.spawns) != 1 {
				t.Fatalf("spawns = %d, want 1", len(f.launcher.spawns))
			}
			got, ok := f.launcher.spawns[0].Env["ALLOT_HUB_URL"]
			if !ok || got != tc.want {
				t.Fatalf("ALLOT_HUB_URL = %q (present=%v), want %q", got, ok, tc.want)
			}
		})
	}
}

func TestWorkers_SpawnAttemptPerSpawn(t *testing.T) {
	f := newWorkerFixture(t, `{}`, `{"combine_repo":"flow"}`, false)
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	f.transition(t, "trn_df_gate")
	f.reject(t)
	if len(f.launcher.spawns) != 2 {
		t.Fatalf("spawns = %d, want 2", len(f.launcher.spawns))
	}
	first, second := f.launcher.spawns[0].Env[EnvSpawnAttemptID], f.launcher.spawns[1].Env[EnvSpawnAttemptID]
	if first == "" || second == "" || first == second {
		t.Fatalf("spawn attempts = %q, %q: want two different ones", first, second)
	}
	if _, ok := f.launcher.spawns[0].Env["NEXUS_VM_ID"]; ok {
		t.Fatal("Flow must never set NEXUS_VM_ID")
	}
	a, err := f.store.GetHoldAttempt(context.Background(), domain.HoldTargetWorker, "wkr_wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	if a.SpawnAttemptID != second || a.VMID != "vm-1" {
		t.Fatalf("recorded attempt = %+v, want %s on vm-1", a, second)
	}
}
