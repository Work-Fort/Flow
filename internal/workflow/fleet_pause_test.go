// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// pauseNexus is a Nexus with a worker VM "vm-<item>" and a tool VM "tool-<item>" per
// item. Holding a held VM returns its hold; a release needs the current generation.
type pauseNexus struct {
	*inspectingLauncher

	mu       sync.Mutex
	holds    map[string]*nexusv1.VmHold // by VM ID
	gens     map[string]uint32
	released []string
	tools    map[string]*domain.ToolVM // by item
	revoked  map[string]int
	down     bool
}

func (n *pauseNexus) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	h, err := n.inspectingLauncher.SpawnWorker(ctx, spec)
	h.VMID = "vm-" + spec.WorkItemID
	n.mu.Lock()
	defer n.mu.Unlock()
	n.tools[spec.WorkItemID] = &domain.ToolVM{VMID: "tool-" + spec.WorkItemID, State: domain.WorkerStateRunning}
	return h, err
}

func (n *pauseNexus) HoldVM(_ context.Context, vmID string, req *nexusv1.HoldVmRequest) (*nexusv1.VmHold, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down {
		return nil, domain.ErrRuntimeUnavailable
	}
	if n.holds[vmID] == nil {
		n.gens[vmID]++
		n.holds[vmID] = &nexusv1.VmHold{Held: true, Generation: n.gens[vmID], HoldId: req.GetHoldId()}
	}
	return &nexusv1.VmHold{Held: true, Generation: n.gens[vmID], HoldId: n.holds[vmID].GetHoldId()}, nil
}

func (n *pauseNexus) ReleaseVM(_ context.Context, vmID string, req *nexusv1.ReleaseVmRequest) (*nexusv1.VmHold, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if h := n.holds[vmID]; h == nil || h.GetGeneration() != req.GetGeneration() || req.GetResume() {
		return nil, fmt.Errorf("hold_generation: %w", domain.ErrInvalidState)
	}
	delete(n.holds, vmID)
	n.released = append(n.released, vmID)
	return &nexusv1.VmHold{Generation: req.GetGeneration()}, nil
}

func (n *pauseNexus) EnsureToolVM(_ context.Context, spec domain.ToolVMSpec) (*domain.ToolVMGrant, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return &domain.ToolVMGrant{ToolVM: *n.tools[spec.WorkItemID]}, nil
}

func (n *pauseNexus) InspectToolVM(_ context.Context, itemID, _ string) (*domain.ToolVM, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.tools[itemID] == nil {
		return nil, domain.ErrNotFound
	}
	vm := *n.tools[itemID]
	return &vm, nil
}

func (n *pauseNexus) HoldToolVM(_ context.Context, itemID, _, holdID, _ string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	vm := n.tools[itemID]
	if vm == nil {
		return domain.ErrNotFound
	}
	n.revoked[itemID]++
	if !vm.Held {
		vm.Held, vm.HoldID = true, holdID
	}
	vm.State = domain.WorkerStateStopped
	return nil
}

func (n *pauseNexus) ReleaseToolVM(_ context.Context, vm domain.ToolVM) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	t := n.tools[strings.TrimPrefix(vm.VMID, "tool-")]
	t.Held, t.HoldID, t.State = false, "", domain.WorkerStateRunning
	return nil
}

func (n *pauseNexus) RemoveToolVM(_ context.Context, ref domain.ToolVMRef) (*domain.ToolVM, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	vm := n.tools[ref.WorkItemID]
	delete(n.tools, ref.WorkItemID)
	return vm, nil
}

// fakePauses is a Hive whose pauses the test sets.
type fakePauses struct {
	domain.FleetPauseSource
	read func() (*domain.FleetPause, error)
}

func (f *fakePauses) ReadFleetPause(context.Context) (*domain.FleetPause, error) { return f.read() }
func (f *fakePauses) WatchFleetPause(ctx context.Context, _ uint64) (*domain.FleetPause, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// pauseFixture has the instances ins_a and ins_b of the teams alpha (tm_a) and beta
// (tm_b), which they name by their slugs.
type pauseFixture struct {
	store domain.Store
	svc   *Service
	nexus *pauseNexus
	teams *fakeTeams
	rev   uint64
}

func newPauseFixture(t *testing.T, store domain.Store, runtimeCfg string) *pauseFixture {
	t.Helper()
	ctx := context.Background()
	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	for id, team := range map[string]string{"ins_a": "alpha", "ins_b": "beta"} {
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: id, TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: team, Name: id, Status: domain.InstanceStatusActive,
			IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_" + id, InstanceID: id, AdapterType: RuntimeAdapterType, Config: json.RawMessage(runtimeCfg)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	f := &pauseFixture{store: store, rev: 10,
		nexus: &pauseNexus{inspectingLauncher: newInspectingLauncher(), holds: map[string]*nexusv1.VmHold{}, gens: map[string]uint32{},
			tools: map[string]*domain.ToolVM{}, revoked: map[string]int{}},
		teams: &fakeTeams{teams: []domain.DirectoryTeam{{ID: "tm_a", Slug: "alpha"}, {ID: "tm_b", Slug: "beta"}}}}
	f.restart()
	return f
}

// restart replaces the service, which then knows what the store has.
func (f *pauseFixture) restart() {
	f.svc = New(f.store, nil, evaluators.New()).WithWorkers(f.nexus, WorkerDefaults{Image: "img"}).WithHoldVM(f.nexus).
		WithHoldConfirmWindow(time.Hour).WithTeamDirectory(f.teams).WithFleetPause(&fakePauses{})
	f.svc.workers.sync = true
	f.svc.loadFleetPause(context.Background())
}

// pause makes p, with the next revision, what Hive says.
func (f *pauseFixture) pause(p domain.FleetPause) {
	f.rev++
	p.Revision = f.rev
	f.svc.observeFleetPause(context.Background(), p)
	f.svc.SyncPauseHolds(context.Background())
	f.svc.WaitAutoStart()
}

func (f *pauseFixture) add(t *testing.T, inst, id string) {
	t.Helper()
	if err := f.store.CreateWorkItem(context.Background(), &domain.WorkItem{ID: id, InstanceID: inst, Title: id, CurrentStepID: "stp_df_triage", Fields: json.RawMessage(`{"combine_repo":"flow"}`)}); err != nil {
		t.Fatal(err)
	}
}

func (f *pauseFixture) start(t *testing.T, inst, id string) {
	t.Helper()
	f.add(t, inst, id)
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: id, TransitionID: "trn_df_start", ActorAgentID: "a"}); err != nil {
		t.Fatal(err)
	}
}

func (f *pauseFixture) running(id string) bool {
	f.nexus.inspectingLauncher.mu.Lock()
	defer f.nexus.inspectingLauncher.mu.Unlock()
	return f.nexus.status[id].State == domain.WorkerStateRunning
}

// want checks which workers run, and whose VMs are held.
func (f *pauseFixture) want(t *testing.T, what string, running, held []string) {
	t.Helper()
	for _, id := range []string{"wi_a", "wi_b", "wi_a2", "wi_b2"} {
		if got, want := f.running(id), slices.Contains(running, id); got != want {
			t.Errorf("%s: %s runs = %v, want %v", what, id, got, want)
		}
		f.nexus.mu.Lock()
		vm, tool := f.nexus.holds["vm-"+id] != nil, f.nexus.tools[id]
		toolHeld := tool != nil && tool.Held && tool.State == domain.WorkerStateStopped
		f.nexus.mu.Unlock()
		if want := slices.Contains(held, id); vm != want || toolHeld != want {
			t.Errorf("%s: %s: worker VM held = %v, tool VM held = %v, want %v", what, id, vm, toolHeld, want)
		}
	}
}

func afterTurn() domain.AgentPauseState {
	return domain.AgentPauseState{Paused: true, Mode: domain.AgentPauseAfterTurn, Reason: "maintenance"}
}

func (f *pauseFixture) immediate() domain.AgentPauseState {
	return domain.AgentPauseState{Paused: true, Mode: domain.AgentPauseImmediate, Reason: "stop", LastStopRevision: f.rev + 1}
}

func teamPause(id string, st domain.AgentPauseState) domain.FleetPause {
	return domain.FleetPause{Teams: map[string]domain.AgentPauseState{id: st}}
}

const pauseToolVM = `{"tool_vm":{"image":"img"},"worker_identity":"dev"}`

// A pause of a team, which the instance names by its slug, stops the starts of that team
// only, and just an immediate one holds the VMs of its workers.
func TestScopedPauseBlocksOnlyTargetedTeam(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPauseFixture(t, store, pauseToolVM)
		f.start(t, "ins_a", "wi_a")
		f.start(t, "ins_b", "wi_b")

		f.pause(teamPause("tm_a", afterTurn()))
		f.start(t, "ins_a", "wi_a2")
		f.start(t, "ins_b", "wi_b2")
		f.want(t, "team after turn", []string{"wi_a", "wi_b", "wi_b2"}, nil)
		if info, err := f.svc.InspectItemWorker(t.Context(), "wi_a2"); err != nil || info.State != WorkerStateHeld {
			t.Errorf("worker = %+v, %v; want held", info, err)
		}
		if _, err := f.svc.RestartItemWorker(t.Context(), "wi_a", "kaz"); !errors.Is(err, domain.ErrInvalidState) {
			t.Errorf("restart during a pause: %v", err)
		}
		// The turn that is still running needs its tool VM.
		a, _ := f.svc.CurrentHoldAttempt(t.Context(), domain.HoldTargetWorker, "wkr_wi_a")
		req := WorkerToolVMRequest{WorkItemID: "wi_a", CallerIDs: []string{"dev"}, SpawnAttemptID: a.SpawnAttemptID}
		if _, err := f.svc.CreateWorkerToolVM(t.Context(), req); err != nil {
			t.Errorf("tool VM after turn: %v", err)
		}

		f.pause(teamPause("tm_a", f.immediate())) // escalated
		f.want(t, "team immediate", []string{"wi_a", "wi_b", "wi_b2"}, []string{"wi_a"})
		if _, err := f.svc.CreateWorkerToolVM(t.Context(), req); !errors.Is(err, domain.ErrInvalidState) {
			t.Errorf("tool VM while stopped: %v", err)
		}

		f.pause(domain.FleetPause{})
		f.want(t, "resumed", []string{"wi_a", "wi_a2", "wi_b", "wi_b2"}, nil)
		if len(f.nexus.teardowns) != 0 {
			t.Errorf("removed VMs: %v", f.nexus.teardowns)
		}
		if _, err := f.svc.CreateWorkerToolVM(t.Context(), req); err != nil {
			t.Errorf("tool VM after the resume: %v", err)
		}
	})
}

// The Fort and a team are resumed on their own: what one of them covers stays paused.
func TestFleetPause_ScopesResumeIndependently(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPauseFixture(t, store, pauseToolVM)
		f.start(t, "ins_a", "wi_a")
		f.start(t, "ins_b", "wi_b")
		stop := f.immediate()
		both := teamPause("tm_a", stop)
		both.Fort = stop
		f.pause(both)
		f.start(t, "ins_b", "wi_b2")
		f.want(t, "both", []string{"wi_a", "wi_b"}, []string{"wi_a", "wi_b"})

		// A broader pause that is only after the turn doesn't let go either.
		both.Fort = afterTurn()
		f.pause(both)
		f.want(t, "fort after turn", []string{"wi_a", "wi_b"}, []string{"wi_a", "wi_b"})

		f.pause(teamPause("tm_a", stop))
		f.want(t, "fort resumed", []string{"wi_a", "wi_b", "wi_b2"}, []string{"wi_a"})
		f.pause(domain.FleetPause{})
		f.want(t, "team resumed", []string{"wi_a", "wi_b", "wi_b2"}, nil)
	})
}

// A hold on a worker and a pause in Hive end on their own, whichever came first, also if
// Flow restarts in between.
func TestFlowAndHiveReleaseIndependentlyAcrossRestart(t *testing.T) {
	for _, holdFirst := range []bool{true, false} {
		for _, resumeFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("holdFirst=%v,resumeFirst=%v", holdFirst, resumeFirst), func(t *testing.T) {
				onBothStores(t, func(t *testing.T, store domain.Store) {
					f := newPauseFixture(t, store, pauseToolVM)
					f.start(t, "ins_a", "wi_a")
					f.start(t, "ins_b", "wi_b")
					var h *domain.Hold
					hold := func() {
						h = holdWorker(t, f.svc, "wi_a")
						waitUntil(t, "Nexus to confirm the hold", func() bool {
							now, err := store.GetHold(t.Context(), h.ID)
							return err == nil && now.VM.VMGeneration != nil
						})
					}
					if holdFirst {
						hold()
					}
					f.pause(domain.FleetPause{Fort: f.immediate()})
					if !holdFirst {
						hold()
					}
					all := []string{"wi_a", "wi_b"}
					f.want(t, "held and paused", all, all)
					f.restart()
					f.svc.SyncPauseHolds(t.Context())
					f.want(t, "after a restart", all, all)

					if resumeFirst {
						f.pause(domain.FleetPause{})
						f.want(t, "resumed", all, []string{"wi_a"})
						f.restart()
						f.svc.SyncPauseHolds(t.Context())
						f.want(t, "resumed, after a restart", all, []string{"wi_a"})
						releaseHold(t, f.svc, h)
					} else {
						releaseHold(t, f.svc, h)
						time.Sleep(50 * time.Millisecond) // the release goes on in the background
						f.want(t, "released", all, all)
						f.restart()
						f.pause(domain.FleetPause{})
					}
					waitUntil(t, "the VM to be released", func() bool {
						f.nexus.mu.Lock()
						defer f.nexus.mu.Unlock()
						return f.nexus.holds["vm-wi_a"] == nil
					})
					f.want(t, "both ended", all, nil)
					if n := len(slices.DeleteFunc(slices.Clone(f.nexus.released), func(id string) bool { return id != "vm-wi_a" })); n != 1 {
						t.Errorf("the VM was released %d times, want 1", n)
					}
				})
			})
		}
	}
}

// What Flow knew counts after a restart until Hive answers, and nothing starts before
// Hive was asked. A pause that ended while Flow was down is released.
func TestFleetPause_Restart(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPauseFixture(t, store, pauseToolVM)
		f.start(t, "ins_a", "wi_a")
		f.pause(domain.FleetPause{Fort: f.immediate()})
		f.restart()
		f.start(t, "ins_b", "wi_b")
		f.want(t, "Hive is down", []string{"wi_a"}, []string{"wi_a"})

		f.restart()
		answer := make(chan struct{})
		f.svc.WithFleetPause(&fakePauses{read: func() (*domain.FleetPause, error) {
			<-answer
			return &domain.FleetPause{Revision: f.rev + 1}, nil
		}})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.svc.PrepareFleetPause(ctx)
		go f.svc.RunFleetPause(ctx)
		f.svc.StartAutoStart(ctx)
		f.svc.RetryWorkerStarts()
		f.want(t, "Hive is asked", []string{"wi_a"}, []string{"wi_a"})
		close(answer)
		waitUntil(t, "the resume", func() bool {
			recs, err := store.ListWorkerPauseHolds(t.Context())
			return err == nil && len(recs) == 0 && f.running("wi_b")
		})
		waitUntil(t, "the tool VM", func() bool { vm, _ := f.nexus.InspectToolVM(ctx, "wi_a", ""); return !vm.Held })
		f.want(t, "resumed", []string{"wi_a", "wi_b"}, nil)
		cancel()
		f.svc.WaitAutoStart()
	})
}

// A Hive without the endpoint, or that never answered, pauses nothing.
func TestFleetPause_NoHive(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPauseFixture(t, store, pauseToolVM)
		f.svc.WithFleetPause(&fakePauses{read: func() (*domain.FleetPause, error) { return nil, domain.ErrNotFound }})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.svc.PrepareFleetPause(ctx)
		go f.svc.RunFleetPause(ctx)
		f.svc.awaitFleetPause(ctx)
		f.start(t, "ins_a", "wi_a")
		waitUntil(t, "the worker", func() bool { return f.running("wi_a") })

		f.restart()
		f.svc.WithFleetPause(nil).PrepareFleetPause(ctx)
		f.svc.RunFleetPause(ctx)
		f.start(t, "ins_b", "wi_b")
		f.want(t, "no Hive", []string{"wi_a", "wi_b"}, nil)
	})
}

// A stop that was over before Flow heard of it still ends what runs in the tool VMs, once.
// One from before Flow followed the pauses doesn't.
func TestFleetPause_MissedStop(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPauseFixture(t, store, pauseToolVM)
		f.start(t, "ins_a", "wi_a")
		f.pause(domain.FleetPause{Fort: domain.AgentPauseState{LastStopRevision: 5}})
		if n := f.nexus.revoked["wi_a"]; n != 0 {
			t.Fatalf("an old stop revoked the tokens %d times", n)
		}
		f.rev++
		missed := domain.FleetPause{Fort: domain.AgentPauseState{LastStopRevision: f.rev}}
		f.pause(missed)
		f.restart()
		f.pause(missed)
		if n := f.nexus.revoked["wi_a"]; n != 1 {
			t.Errorf("the tokens were revoked %d times, want once", n)
		}
		f.want(t, "after the stop", []string{"wi_a"}, nil)

		// Stopped, resumed and paused after the turn since: it is held.
		st := afterTurn()
		f.rev++
		st.LastStopRevision = f.rev
		f.pause(domain.FleetPause{Fort: st})
		f.want(t, "paused after a missed stop", []string{"wi_a"}, []string{"wi_a"})
	})
}

// Holds that Nexus didn't take are tried again, and a frozen VM stops with the resume.
func TestFleetPause_NexusDownThenFrozen(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPauseFixture(t, store, pauseToolVM)
		f.start(t, "ins_a", "wi_a")
		f.nexus.down = true
		f.pause(domain.FleetPause{Fort: f.immediate()})
		f.nexus.down = false
		f.svc.SyncPauseHolds(t.Context())
		f.want(t, "Nexus is back", []string{"wi_a"}, []string{"wi_a"})

		if h, err := f.svc.NexusHoldEvent(t.Context(), "vm-wi_a", "held", &nexusv1.VmHold{Held: true, Generation: 1, HoldId: pauseHoldID("wi_a")}); h != nil || err != nil {
			t.Errorf("the pause's own hold became a hold of the worker: %+v, %v", h, err)
		}
		if _, err := f.svc.NexusHoldEvent(t.Context(), "vm-wi_a", "paused", &nexusv1.VmHold{Held: true, Generation: 1, HoldId: pauseHoldID("wi_a")}); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the freeze to be recorded", func() bool {
			rec, err := store.GetWorkerPauseHold(t.Context(), "wi_a")
			return err == nil && rec.VMPaused
		})
		f.pause(domain.FleetPause{})
		if a, err := f.svc.CurrentHoldAttempt(t.Context(), domain.HoldTargetWorker, "wkr_wi_a"); err != nil || !a.AwaitStop {
			t.Errorf("attempt = %+v, %v; want one that awaits the stop of its VM", a, err)
		}
	})
}

// While the team directory can't be read, a paused team's name can't be resolved: the
// instance starts nothing, unless its team is known from before.
func TestFleetPause_TeamDirectoryDown(t *testing.T) {
	f := newPauseFixture(t, newWorkerFixture(t, "", `{}`, false).store, pauseToolVM)
	f.teams.err = domain.ErrRuntimeUnavailable
	f.pause(teamPause("tm_a", afterTurn()))
	f.start(t, "ins_b", "wi_b")
	f.want(t, "directory down", nil, nil)
	f.teams.err = nil
	f.svc.RetryWorkerStarts()
	f.want(t, "directory back", []string{"wi_b"}, nil)
	f.teams.err = domain.ErrRuntimeUnavailable
	f.svc.pause.teams["beta"] = pauseTeam{id: "tm_b"} // read long ago
	f.start(t, "ins_b", "wi_b2")
	f.want(t, "team known", []string{"wi_b", "wi_b2"}, nil)
}

// auto_start leaves the items of a paused team in their step, and starts them on resume.
func TestFleetPause_AutoStart(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPauseFixture(t, store, `{"auto_start":true}`)
		f.pause(teamPause("tm_a", afterTurn()))
		f.add(t, "ins_a", "wi_a")
		f.add(t, "ins_b", "wi_b")
		f.svc.RunAutoStart(t.Context())
		f.svc.WaitAutoStart()
		f.want(t, "paused", []string{"wi_b"}, nil)
		if w, err := store.GetWorkItem(t.Context(), "wi_a"); err != nil || w.CurrentStepID != "stp_df_triage" {
			t.Errorf("item = %+v, %v; want it in its first step", w, err)
		}
		f.pause(domain.FleetPause{})
		f.want(t, "resumed", []string{"wi_a", "wi_b"}, nil)
	})
}
