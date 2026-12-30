// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

const (
	nodeA = "http://a:8377"
	nodeB = "http://b:8377"
)

// nodesLauncher runs workers on several nodes, like the Nexus driver.
type nodesLauncher struct {
	nodes  []string
	vms    map[string]map[string]string // node -> work item -> state
	full   map[string]bool
	down   map[string]bool
	drives map[string]map[string]string // node -> drive ID -> name
	refuse map[string]error             // node -> error of every start
	calls  []string                     // "<operation> <item>@<node asked for>"
}

func newNodesLauncher() *nodesLauncher {
	return &nodesLauncher{nodes: []string{nodeA, nodeB}, vms: map[string]map[string]string{nodeA: {}, nodeB: {}}, full: map[string]bool{}, down: map[string]bool{}}
}

func (l *nodesLauncher) WorkerNodes() []string { return l.nodes }

func (l *nodesLauncher) candidates(node string) ([]string, error) {
	node = strings.TrimRight(node, "/")
	if node == "" {
		return l.nodes, nil
	}
	if !slices.Contains(l.nodes, node) {
		return nil, fmt.Errorf("%s: %w", node, domain.ErrValidation)
	}
	return []string{node}, nil
}

// find notes the call and returns the node with the item's worker.
func (l *nodesLauncher) find(op, item, node string) (string, error) {
	l.calls = append(l.calls, op+" "+item+"@"+node)
	nodes, err := l.candidates(node)
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		if l.down[n] {
			return "", fmt.Errorf("%s: %w", n, domain.ErrRuntimeUnavailable)
		}
		if l.vms[n][item] != "" {
			return n, nil
		}
	}
	return "", domain.ErrNotFound
}

func (l *nodesLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	nodes := spec.NodeURLs
	if len(nodes) == 0 {
		var err error
		if nodes, err = l.candidates(spec.NodeURL); err != nil {
			return domain.WorkerHandle{}, err
		}
	}
	if spec.KeepWorkspace {
		nodes = []string{spec.WorkspaceNode}
	}
	var full []string
	for _, n := range nodes {
		n = strings.TrimRight(n, "/")
		if l.vms[n][spec.WorkItemID] != domain.WorkerStateRunning {
			if l.down[n] {
				continue
			}
			if err := l.refuse[n]; err != nil {
				if len(nodes) == 1 {
					return domain.WorkerHandle{}, err
				}
				continue
			}
			if l.full[n] {
				full = append(full, n)
				continue
			}
			spec.WillStart(ctx, domain.WorkerPlacement{NodeURL: n})
			l.vms[n][spec.WorkItemID] = domain.WorkerStateRunning
		}
		return domain.WorkerHandle{VMName: "worker-" + spec.WorkItemID, VMID: "vm-" + spec.WorkItemID, Node: n}, nil
	}
	if len(full) > 0 {
		return domain.WorkerHandle{}, &domain.WorkerCapacityError{Nodes: full, Err: domain.ErrWorkerCapacity}
	}
	return domain.WorkerHandle{}, domain.ErrRuntimeUnavailable
}

func (l *nodesLauncher) InspectWorker(_ context.Context, item, node string) (domain.WorkerStatus, error) {
	n, err := l.find("inspect", item, node)
	if err != nil {
		return domain.WorkerStatus{}, err
	}
	return domain.WorkerStatus{WorkItemID: item, VMID: "vm-" + item, Node: n, State: l.vms[n][item]}, nil
}

func (l *nodesLauncher) WorkerLogs(_ context.Context, item, node string, _ domain.WorkerLogsOpts) (io.ReadCloser, error) {
	n, err := l.find("logs", item, node)
	return io.NopCloser(strings.NewReader("log on " + n)), err
}

func (l *nodesLauncher) StopWorker(_ context.Context, item, node string, _ time.Duration) error {
	n, err := l.find("stop", item, node)
	if err == nil {
		l.vms[n][item] = domain.WorkerStateStopped
	}
	return err
}

func (l *nodesLauncher) TeardownWorker(_ context.Context, item, node string) error {
	n, err := l.find("teardown", item, node)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err == nil {
		delete(l.vms[n], item)
	}
	return err
}

// nodesFixture has the item wi_wk of an instance with the runtime config cfg.
type nodesFixture struct {
	*workerFixture
	l     *nodesLauncher
	clock time.Time
}

func newNodesFixture(t *testing.T, store domain.Store, cfg string) *nodesFixture {
	t.Helper()
	f := &nodesFixture{workerFixture: newWorkerFixtureOn(t, store, cfg, `{"combine_repo":"flow"}`, false), l: newNodesLauncher(), clock: time.Now()}
	f.restartFlow()
	return f
}

func (f *nodesFixture) restartFlow() {
	f.svc = New(f.store, nil, evaluators.New()).WithForges(f.forges).WithWorkers(f.l, WorkerDefaults{Image: "img"}).WithWorkerLiveness(time.Second, 0)
	f.svc.workers.sync, f.svc.workers.lastLogSettle = true, time.Millisecond
	f.svc.workers.now = func() time.Time { return f.clock }
}

func (f *nodesFixture) configure(t *testing.T, cfg string) {
	t.Helper()
	inst, err := f.store.GetInstance(t.Context(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	for i := range inst.IntegrationConfigs {
		if inst.IntegrationConfigs[i].AdapterType == RuntimeAdapterType {
			inst.IntegrationConfigs[i].Config = json.RawMessage(cfg)
		}
	}
	if err := f.store.UpdateInstance(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
}

func (f *nodesFixture) start(t *testing.T, id string) {
	t.Helper()
	f.clock = f.clock.Add(time.Second)
	if err := f.store.CreateWorkItem(t.Context(), &domain.WorkItem{ID: id, InstanceID: "ins_wk", Title: id, CurrentStepID: "stp_df_triage",
		Fields: withBranch(t, `{"combine_repo":"flow"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.TransitionItem(t.Context(), TransitionRequest{WorkItemID: id, TransitionID: "trn_df_start", ActorAgentID: "a"}); err != nil {
		t.Fatal(err)
	}
}

// wantOn checks which items have a worker on each node.
func (f *nodesFixture) wantOn(t *testing.T, a, b string) {
	t.Helper()
	for node, want := range map[string]string{nodeA: a, nodeB: b} {
		var got []string
		for id := range f.l.vms[node] {
			got = append(got, id)
		}
		if slices.Sort(got); strings.Join(got, " ") != want {
			t.Errorf("workers on %s = %v, want %q", node, got, want)
		}
	}
}

// wantCalls checks that every call since the last check about item went to node.
func (f *nodesFixture) wantCalls(t *testing.T, item, node string, ops ...string) {
	t.Helper()
	var seen []string
	for _, c := range f.l.calls {
		op, at, _ := strings.Cut(c, " ")
		if id, n, _ := strings.Cut(at, "@"); id == item {
			seen = append(seen, op)
			if n != node {
				t.Errorf("%s, want it on %s", c, node)
			}
		}
	}
	for _, op := range ops {
		if !slices.Contains(seen, op) {
			t.Errorf("calls %v lack %s of %s", f.l.calls, op, item)
		}
	}
	f.l.calls = nil
}

func (f *nodesFixture) latestRun(t *testing.T, id string) *domain.WorkerRun {
	t.Helper()
	r, err := f.svc.latestRun(t.Context(), id)
	if err != nil || r == nil {
		t.Fatalf("latest run of %s: %v, %v", id, r, err)
	}
	return r
}

func TestWorkerNodes_ConfigChangeKeepsRunningWorker(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg    string
		before func(t *testing.T, f *nodesFixture) // before the config changes
	}{
		"other node_url": {cfg: `{"node_url":"` + nodeB + `"}`},
		"node_urls":      {cfg: `{"node_urls":["` + nodeB + `"]}`},
		"unpinned":       {cfg: `{}`},
		// Its run has no node, only its worker_spawned event.
		"before migration 079": {cfg: `{"node_url":"` + nodeB + `"}`, before: func(t *testing.T, f *nodesFixture) {
			if err := f.store.SetWorkerRunNode(t.Context(), f.latestRun(t, "wi_wk").ID, ""); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				ctx := t.Context()
				f := newNodesFixture(t, store, `{"node_url":"`+nodeA+`/"}`)
				f.transition(t, "trn_df_start")
				if r := f.latestRun(t, "wi_wk"); r.NodeURL != nodeA || r.Outcome != domain.WorkerRunRunning {
					t.Fatalf("run = %+v", r)
				}
				if tc.before != nil {
					tc.before(t, f)
				}
				f.configure(t, tc.cfg)
				f.l.down[nodeB] = true // nobody needs it for this worker
				f.l.calls = nil

				info, err := f.svc.InspectItemWorker(ctx, "wi_wk")
				if err != nil || info.State != domain.WorkerStateRunning || info.Live == nil || info.Live.Node != nodeA {
					t.Errorf("info = %+v, %v", info, err)
				}
				logs, err := f.svc.ItemWorkerLogs(ctx, "wi_wk", domain.WorkerLogsOpts{})
				if err != nil {
					t.Fatal(err)
				}
				if b, _ := io.ReadAll(logs); string(b) != "log on "+nodeA || logs.Source != WorkerLogSourceLive {
					t.Errorf("logs = %q from %s", b, logs.Source)
				}
				f.clock = f.clock.Add(time.Hour)
				f.svc.SweepWorkerLiveness(ctx)
				f.wantCalls(t, "wi_wk", nodeA, "inspect", "logs")
				f.wantOn(t, "wi_wk", "")

				if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "op"); err != nil {
					t.Fatal(err)
				}
				f.wantCalls(t, "wi_wk", nodeA, "logs", "stop", "teardown")
				f.wantOn(t, "", "")

				// The next one follows the new config.
				f.l.down[nodeB], f.l.full[nodeA] = false, true
				if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "op"); err != nil {
					t.Fatal(err)
				}
				f.wantOn(t, "", "wi_wk")
				f.l.calls = nil
				f.transition(t, "trn_df_review")
				f.wantCalls(t, "wi_wk", nodeB, "stop", "teardown")
				f.wantOn(t, "", "")
			})
		})
	}
}

func TestWorkerNodes_SeveralNodes(t *testing.T) {
	for name, cfg := range map[string]string{"unpinned": `{}`, "node_urls": `{"node_urls":["` + nodeA + `","` + nodeB + `/"]}`} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := newNodesFixture(t, store, cfg)
				f.start(t, "wi_1")
				f.l.full[nodeA] = true
				f.start(t, "wi_2")
				f.wantOn(t, "wi_1", "wi_2")
				f.l.full[nodeB] = true
				f.start(t, "wi_3")
				if q, err := store.GetQueuedSpawn(t.Context(), "wi_3"); err != nil || !slices.Equal(q.Nodes, []string{nodeA, nodeB}) {
					t.Errorf("queued = %+v, %v; want it to wait for both nodes", q, err)
				}
				f.l.calls = nil
				for id, node := range map[string]string{"wi_1": nodeA, "wi_2": nodeB} {
					if info, err := f.svc.InspectItemWorker(t.Context(), id); err != nil || info.Live == nil || info.Live.Node != node {
						t.Errorf("%s: %+v, %v", id, info, err)
					}
					f.wantCalls(t, id, node, "inspect")
				}
				f.l.full[nodeB] = false // the slot that wi_2 leaves
				if _, err := f.svc.StopItemWorker(t.Context(), "wi_2", "op"); err != nil {
					t.Fatal(err)
				}
				f.wantOn(t, "wi_1", "wi_3")
				f.wantCalls(t, "wi_2", nodeB, "stop", "teardown")
				if _, err := f.svc.StopItemWorker(t.Context(), "wi_1", "op"); err != nil {
					t.Fatal(err)
				}
				f.wantCalls(t, "wi_1", nodeA, "stop", "teardown")
				f.wantOn(t, "", "wi_3")
			})
		})
	}
}

// A start that waits for a full node goes to one that its instance got since, also
// while another start still waits for the full one.
func TestWorkerNodes_WaitingStartGetsNewNode(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newNodesFixture(t, store, `{"node_url":"`+nodeA+`"}`)
		if err := store.CreateInstance(t.Context(), &domain.WorkflowInstance{ID: "ins_a", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: "a",
			IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_a", InstanceID: "ins_a", AdapterType: RuntimeAdapterType, Config: json.RawMessage(`{"node_url":"` + nodeA + `","slot_priority":9}`)}}}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateWorkItem(t.Context(), &domain.WorkItem{ID: "wi_first", InstanceID: "ins_a", Title: "f", CurrentStepID: "stp_df_triage", Fields: withBranch(t, `{"combine_repo":"flow"}`)}); err != nil {
			t.Fatal(err)
		}
		f.l.full[nodeA] = true
		if _, err := f.svc.TransitionItem(t.Context(), TransitionRequest{WorkItemID: "wi_first", TransitionID: "trn_df_start", ActorAgentID: "a"}); err != nil {
			t.Fatal(err)
		}
		f.start(t, "wi_1")
		f.wantOn(t, "", "")
		f.configure(t, `{}`)
		// While node B cannot run it, it keeps waiting for node A.
		for _, err := range []error{domain.ErrNotFound, domain.ErrRuntimeUnavailable, domain.ErrCredentialShareRefused} {
			f.l.refuse = map[string]error{nodeB: err}
			f.clock = f.clock.Add(time.Hour)
			f.svc.retryQueuedSpawns(spawnWake{})
			if q, qerr := store.GetQueuedSpawn(t.Context(), "wi_1"); qerr != nil || q.WaitingFor != domain.SpawnWaitSlot || !slices.Equal(q.Nodes, []string{nodeA}) {
				t.Fatalf("%v: queued = %+v, %v; want it to wait for node A", err, q, qerr)
			}
		}
		f.l.refuse = nil
		f.clock = f.clock.Add(time.Hour)
		f.svc.retryQueuedSpawns(spawnWake{})
		f.wantOn(t, "", "wi_1")
	})
}

// Flow stopped right after it started a worker on node A, and the config names
// node B since: there must be no second worker.
func TestWorkerNodes_LeftoverStart(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newNodesFixture(t, store, `{"node_url":"`+nodeB+`"}`)
		f.start(t, "wi_1")
		f.l.vms[nodeA]["wi_1"], f.l.vms[nodeB] = domain.WorkerStateRunning, map[string]string{}
		if err := store.CreateWorkItem(t.Context(), &domain.WorkItem{ID: "wi_2", InstanceID: "ins_wk", Title: "2", CurrentStepID: "stp_df_in_progress", Fields: withBranch(t, `{}`)}); err != nil {
			t.Fatal(err)
		}
		f.l.vms[nodeA]["wi_2"] = domain.WorkerStateRunning
		now := f.clock.UTC()
		if err := store.PutQueuedSpawn(t.Context(), &domain.QueuedSpawn{WorkItemID: "wi_2", InstanceID: "ins_wk", WaitingFor: domain.SpawnWaitStart, Token: "t", RunID: "run_2", QueuedAt: now, NextRetryAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.AddWorkerRun(t.Context(), &domain.WorkerRun{ID: "run_2", WorkItemID: "wi_2", InstanceID: "ins_wk", SpawnedAt: now, WorkerRunEnd: domain.WorkerRunEnd{Outcome: domain.WorkerRunPending}}); err != nil {
			t.Fatal(err)
		}
		f.svc.recordRunNode(t.Context(), "wi_2", "run_2", nodeA)

		f.l.down[nodeA] = true
		f.svc.retryQueuedSpawns(spawnWake{all: true})
		f.wantOn(t, "wi_1 wi_2", "")
		if r := f.latestRun(t, "wi_2"); r.Outcome != domain.WorkerRunPending {
			t.Errorf("run = %+v while its node is down", r)
		}
		f.l.down[nodeA] = false
		f.clock = f.clock.Add(time.Hour)
		f.svc.retryQueuedSpawns(spawnWake{all: true})
		f.wantOn(t, "wi_1 wi_2", "")
		if r := f.latestRun(t, "wi_2"); r.ID != "run_2" || r.Outcome != domain.WorkerRunRunning || r.NodeURL != nodeA {
			t.Errorf("run = %+v, want it adopted on node A", r)
		}
	})
}

// A stop can be requested while the start runs: only the run knows where the
// worker went.
func TestWorkerNodes_TeardownFollowsTheRun(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newNodesFixture(t, store, `{}`)
		f.l.full[nodeA] = true
		f.transition(t, "trn_df_start")
		f.l.calls = nil
		inst, err := store.GetInstance(t.Context(), "ins_wk")
		if err != nil {
			t.Fatal(err)
		}
		rec := &domain.WorkerTeardown{WorkItemID: "wi_wk", InstanceID: "ins_wk", NodeURL: nodeA, Token: "t"}
		if err := f.svc.attemptTeardown(t.Context(), inst, rec, ""); err != nil {
			t.Fatal(err)
		}
		f.wantCalls(t, "wi_wk", nodeB, "teardown")
		f.wantOn(t, "", "")
	})
}

// A node that was taken out of --nexus-urls is given up on.
func TestWorkerNodes_RemovedNode(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newNodesFixture(t, store, `{}`)
		f.transition(t, "trn_df_start")
		f.l.nodes = []string{nodeB}
		if _, err := f.svc.RestartItemWorker(t.Context(), "wi_wk", "op"); err != nil {
			t.Fatal(err)
		}
		f.wantOn(t, "wi_wk", "wi_wk")
	})
}

func TestCheckInstanceRuntimeConfig_Nodes(t *testing.T) {
	svc := New(nil, nil, evaluators.New()).WithWorkers(newNodesLauncher(), WorkerDefaults{})
	for cfg, want := range map[string]string{
		`{}`:                               "",
		`{"node_url":"` + nodeA + `/"}`:    "",
		`{"node_urls":[]}`:                 "",
		`{"node_urls":["` + nodeB + `/"]}`: "",
		`{"node_url":"","node_urls":["` + nodeB + `"]}`:              "",
		`{"node_url":"http://x"}`:                                    "is not one of the Nexus nodes for workers",
		`{"node_urls":["` + nodeA + `","http://x"]}`:                 "is not one of the Nexus nodes for workers",
		`{"node_urls":[" "]}`:                                        "empty entry",
		`{"node_urls":"` + nodeA + `"}`:                              "must be a list",
		`{"node_url":"` + nodeA + `","node_urls":["` + nodeA + `"]}`: "not both",
	} {
		err := svc.CheckInstanceRuntimeConfig([]domain.IntegrationConfig{{AdapterType: "runtime", Config: json.RawMessage(cfg)}})
		if want == "" && err != nil || want != "" && (!errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", cfg, err, want)
		}
	}
}

// drivesLauncher also knows its drives.
type drivesLauncher struct{ *nodesLauncher }

func (l drivesLauncher) WorkerDriveName(_ context.Context, ref, node string) (string, error) {
	nodes, err := l.candidates(node)
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		if l.down[n] {
			return "", domain.ErrRuntimeUnavailable
		}
		for id, name := range l.drives[n] {
			if ref == id || ref == name {
				return name, nil
			}
		}
	}
	return "", domain.ErrNotFound
}

func TestWorkerResources_CheckedOnEachNode(t *testing.T) {
	l := drivesLauncher{newNodesLauncher()}
	l.drives = map[string]map[string]string{nodeA: {"d_1": "ours"}, nodeB: {"d_1": "theirs", "d_2": "ours"}}
	svc := New(nil, nil, evaluators.New()).WithWorkers(l, WorkerDefaults{})
	resources := domain.NewWorkerResources("ins", "", []*domain.WorkerResource{{WorkerResourceRef: domain.WorkerResourceRef{Kind: domain.WorkerResourceDrive, Name: "ours"},
		Owners: []domain.WorkerResourceOwner{{Kind: domain.WorkerResourceOwnerInstance, ID: "ins"}}}}, nil)
	check := func(cfg, ref string, ok bool) {
		t.Helper()
		inst := &domain.WorkflowInstance{ID: "ins", IntegrationConfigs: []domain.IntegrationConfig{{AdapterType: "runtime", Config: json.RawMessage(cfg)}}}
		err := svc.checkResourceRef(t.Context(), resources, domain.WorkerResourceRef{Kind: domain.WorkerResourceDrive, Name: ref}, svc.nodesOf(inst))
		if ok != (err == nil) || !ok && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s, drive %s: %v", cfg, ref, err)
		}
	}
	both := `{"node_urls":["` + nodeA + `","` + nodeB + `"]}`
	check(`{}`, "ours", true)
	check(both, "ours", true)
	check(`{}`, "d_2", true) // only node B has it
	check(`{"node_url":"`+nodeA+`"}`, "d_1", true)
	check(`{}`, "d_1", false) // another drive on node B
	check(both, "d_1", false)
	l.down[nodeA] = true
	check(`{}`, "d_2", true)
}
