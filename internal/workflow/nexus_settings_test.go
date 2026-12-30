// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// blockedTrust approves all servers but those in it.
type blockedTrust map[string]bool

func (blockedTrust) Admit() func()                                  { return func() {} }
func (b blockedTrust) Allowed(u string, _ domain.NexusPurpose) bool { return !b[u] }

// What a Nexus says about a VM counts only while the node of its worker is
// approved, or all nodes if Flow doesn't know which one that is.
func TestNexusVMEvents_BlockedNode(t *testing.T) {
	for name, tc := range map[string]struct {
		known   bool
		blocked string
		want    bool
	}{
		"its node is blocked":              {true, nodeA, true},
		"another node is blocked":          {true, nodeB, false},
		"unknown node, one is blocked":     {false, nodeB, true},
		"unknown node, all are approved":   {false, "", false},
		"unknown node, stranger's blocked": {false, "http://stranger.example", false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			store, err := sqlite.Open("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			f := newNodesFixture(t, store, `{}`)
			trust := blockedTrust{tc.blocked: true}
			f.svc.WithNexusLive(NewNexusLive(trust))
			if tc.known {
				now := time.Now()
				if err := f.store.AddWorkerRun(ctx, &domain.WorkerRun{ID: "run_1", WorkItemID: "wi_wk", InstanceID: "ins_wk", VMID: "vm_1", NodeURL: nodeA,
					SpawnedAt: now, WorkerRunEnd: domain.WorkerRunEnd{Outcome: domain.WorkerRunRunning}}); err != nil {
					t.Fatal(err)
				}
			}
			attempt := domain.HoldAttempt{TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_wk", SpawnAttemptID: "spa_1", VMID: "vm_1", AwaitStop: true, UpdatedAt: time.Now()}
			if err := f.store.PutHoldAttempt(ctx, attempt); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.NexusHoldEvent(ctx, "vm_1", "held", &nexusv1.VmHold{Held: true, Generation: 1}); errors.Is(err, domain.ErrNexusBlocked) != tc.want || err != nil && !tc.want {
				t.Errorf("held: %v, want blocked = %v", err, tc.want)
			}
			if h, err := f.svc.ActiveHold(ctx, domain.HoldTargetWorker, "wkr_wi_wk"); err != nil || (h == nil) != tc.want {
				t.Errorf("hold = %+v, %v", h, err)
			}
			if err := f.svc.NexusVMStopped(ctx, "vm_1"); errors.Is(err, domain.ErrNexusBlocked) != tc.want || err != nil && !tc.want {
				t.Errorf("stopped: %v, want blocked = %v", err, tc.want)
			}
			if a, err := f.store.GetHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_wi_wk"); err != nil || a.AwaitStop != tc.want {
				t.Errorf("attempt = %+v, %v", a, err)
			}
		})
	}
}

// The hooks of a template refer to the servers that they name, for the template
// itself and for each instance that has it.
func TestNexusReferences_TemplateHooks(t *testing.T) {
	hook, err := json.Marshal(map[string]any{"nexus_url": brokerURL + "/", "job": map[string]any{"build": map[string]any{"profile": "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	f := newNexusFixture(t, string(hook))
	refs, err := f.svc.NexusReferences(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range []string{"", f.inst} {
		if !slices.ContainsFunc(refs, func(r NexusReference) bool {
			return r.Template && r.InstanceID == inst && slices.Equal(r.JobURLs, []string{brokerURL})
		}) {
			t.Errorf("references = %+v, want one of the template with the instance %q", refs, inst)
		}
	}

	hooks := []domain.IntegrationHook{{AdapterType: "nexus", Action: "submit_job", Config: hook}}
	f.svc.WithNexusLive(NewNexusLive(blockedTrust{brokerURL: true}))
	if err := f.svc.CheckTemplateNexusTrust(hooks, nil); !errors.Is(err, domain.ErrValidation) || !errors.Is(err, domain.ErrNexusBlocked) {
		t.Errorf("a new hook for a blocked server: %v", err)
	}
	if err := f.svc.CheckTemplateNexusTrust(hooks, hooks); err != nil {
		t.Errorf("a hook that was there already: %v", err)
	}
}
