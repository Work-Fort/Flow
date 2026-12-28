// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// slowNexus is a Nexus whose job reads take some time, as a settle that
// copies a large artifact does.
type slowNexus struct{ take time.Duration }

func (n slowNexus) SubmitJob(context.Context, json.RawMessage) (*domain.NexusJobStatus, error) {
	return nil, domain.ErrAlreadyExists
}

func (n slowNexus) GetJob(_ context.Context, id string) (*domain.NexusJobStatus, error) {
	time.Sleep(n.take)
	return &domain.NexusJobStatus{ID: id, State: "done", ArtifactsCollected: true}, nil
}

func (slowNexus) JobRemoteDevices(context.Context, string) ([]domain.RemoteDeviceLease, error) {
	return nil, nil
}

func (slowNexus) OpenArtifact(context.Context, string, string) (io.ReadCloser, error) {
	return nil, domain.ErrNotFound
}

func (slowNexus) StepLog(context.Context, string, string, int) (*domain.NexusStepLog, error) {
	return nil, domain.ErrNotFound
}
func (slowNexus) ReplayWebhook(context.Context, string, string) (int, error) { return 0, nil }

// TestNexusSync_OutlivesServerTimeouts syncs an item whose Nexus sync takes
// longer than the server's read and write timeouts.
func TestNexusSync_OutlivesServerTimeouts(t *testing.T) {
	const timeout, take = 200 * time.Millisecond, time.Second
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_nx", Name: "nx", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_build", TemplateID: "tpl_nx", Key: "build", Name: "Build", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_ok", TemplateID: "tpl_nx", Key: "ok", Name: "OK", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{
			{ID: "trn_ok", TemplateID: "tpl_nx", Key: "build_ok", Name: "OK", FromStepID: "stp_build", ToStepID: "stp_ok"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_nx", TemplateID: "tpl_nx", TemplateVersion: 1, Name: "nx"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_nx", InstanceID: "ins_nx", Title: "Build", CurrentStepID: "stp_build"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateNexusJob(ctx, &domain.NexusJob{
		JobID: "flow-wi_nx-1", WorkItemID: "wi_nx", InstanceID: "ins_nx", Seq: 1, WaitStepID: "stp_build",
		OnSuccess: "build_ok", Build: true, Spec: json.RawMessage(`{"id":"flow-wi_nx-1"}`), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	main, _, _, err := NewServers(ServerConfig{Evaluators: evaluators.New(), Store: store, Health: NewHealthService(), Nexus: slowNexus{take: take}})
	if err != nil {
		t.Fatal(err)
	}
	if main.WriteTimeout != 30*time.Second {
		t.Errorf("write timeout %s; other routes must keep 30s", main.WriteTimeout)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	main.ReadTimeout, main.WriteTimeout = timeout, timeout
	go func() { _ = main.Serve(ln) }()
	t.Cleanup(func() { _ = main.Close() })

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post("http://"+ln.Addr().String()+"/v1/items/wi_nx/sync", "application/json", nil)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	defer resp.Body.Close()
	var got struct {
		WorkItem struct {
			CurrentStepID string `json:"current_step_id"`
		} `json:"work_item"`
		Transitioned bool   `json:"transitioned"`
		NexusErrors  string `json:"nexus_errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK || !got.Transitioned || got.WorkItem.CurrentStepID != "stp_ok" {
		t.Fatalf("status %d, %+v, %v", resp.StatusCode, got, err)
	}
}
