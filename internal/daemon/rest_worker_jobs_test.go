// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// jobNexus finishes every job at once.
type jobNexus struct{}

func (jobNexus) status(id string) *domain.NexusJobStatus {
	return &domain.NexusJobStatus{ID: id, State: "done", Build: true, ArtifactsCollected: true,
		Artifacts: []domain.NexusArtifact{{Name: "out/a b.html", Bytes: 4, SHA256: "ff"}}}
}
func (n jobNexus) SubmitJob(_ context.Context, spec json.RawMessage) (*domain.NexusJobStatus, error) {
	var doc struct {
		ID string `json:"id"`
	}
	err := json.Unmarshal(spec, &doc)
	return &domain.NexusJobStatus{ID: doc.ID, State: "pending", Build: true}, err
}
func (n jobNexus) GetJob(_ context.Context, id string) (*domain.NexusJobStatus, error) {
	return n.status(id), nil
}
func (jobNexus) ReplayWebhook(context.Context, string, string) (int, error) { return 0, nil }
func (jobNexus) JobRemoteDevices(context.Context, string) ([]domain.RemoteDeviceLease, error) {
	return nil, nil
}

func (jobNexus) OpenArtifact(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("<b/>")), nil
}
func (jobNexus) StepLog(_ context.Context, id, step string, tail int) (*domain.NexusStepLog, error) {
	switch step {
	case "none":
		return nil, domain.ErrNotFound
	case "refused":
		return nil, domain.ErrPermissionDenied
	}
	return &domain.NexusStepLog{Text: fmt.Sprintf("%s %s %d\n", id, step, tail), Truncated: true}, nil
}

type tipForge struct{ domain.GitForge }

const workerJobTip = "0123456789abcdef0123456789abcdef01234567"

func (tipForge) Name() string { return "combine" }
func (tipForge) CompareBranch(context.Context, string, string, string) (*domain.BranchComparison, error) {
	return nil, domain.ErrNotFound
}
func (tipForge) BranchTip(context.Context, string, string) (string, error) { return workerJobTip, nil }
func (tipForge) BranchContains(context.Context, string, string, string) (bool, error) {
	return true, nil
}

func newWorkerJobsServer(t *testing.T) (*http.ServeMux, *server.MCPServer) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(workflow.SeedBuiltinTemplates(ctx, store))
	must(store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_test", Name: "test"}))
	must(store.CreateProject(ctx, &domain.Project{ID: "prj_alpha", Name: "alpha", ChannelName: "#alpha", VocabularyID: "voc_test"}))
	must(store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_1", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "tm_1", ProjectID: "prj_alpha", Name: "alpha", Status: domain.InstanceStatusActive,
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_1", InstanceID: "ins_1", AdapterType: workflow.RuntimeAdapterType, Config: json.RawMessage(`{"worker_identity":"alpha-dev","job_profiles":["go"]}`)},
			{ID: "ic_2", InstanceID: "ins_1", AdapterType: "combine", Config: json.RawMessage(`{"repo":"alpha"}`)},
		},
	}))
	must(store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_1", InstanceID: "ins_1", Title: "t", CurrentStepID: "stp_df_in_progress",
		Priority: domain.PriorityNormal, Fields: json.RawMessage(`{"combine_branch":"feat/x"}`)}))
	must(store.PutHoldAttempt(ctx, domain.HoldAttempt{TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_1", SpawnAttemptID: "spa_1", VMID: "vm_1", UpdatedAt: time.Now()}))

	path := filepath.Join(t.TempDir(), "permissions.hujson")
	must(os.WriteFile(path, []byte(`{"flow": [
		{"project": "alpha", "principals": ["alpha-dev", "lead"], "capabilities": ["work_item:read", "work_item:write"]},
		{"project": "alpha", "principals": ["reader"], "capabilities": ["work_item:read"]}
	]}`), 0o600))
	pol, err := policy.NewReloader(ctx, path, time.Second)
	must(err)
	t.Cleanup(pol.Close)
	authz := NewAuthzService(store, pol)
	reg := domain.NewForgeRegistry()
	reg.Register(tipForge{})
	svc := workflow.New(store, nil, evaluators.New()).WithNexus(jobNexus{}, "wh_1").WithForges(reg)

	mux := http.NewServeMux()
	registerWorkerJobRoutes(humago.New(mux, huma.DefaultConfig("test", "1")), svc, authz)
	tools := server.NewMCPServer("test", "1")
	RegisterTools(tools, MCPDeps{Store: store, Svc: svc, Authz: authz})
	return mux, tools
}

func asUser(ctx context.Context, user string) context.Context {
	return flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: user, Username: user, AuthMethod: "oidc"})
}

func TestWorkerJobs_REST(t *testing.T) {
	mux, _ := newWorkerJobsServer(t)
	do := func(user, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req.WithContext(asUser(req.Context(), user)))
		return rec
	}
	run := func(attempt string) string {
		return fmt.Sprintf(`{"commands":["go test ./..."],"commit":%q,"spawn_attempt_id":%q}`, workerJobTip, attempt)
	}
	keyed := func(command string) string {
		return fmt.Sprintf(`{"commands":[%q],"commit":%q,"spawn_attempt_id":"spa_1","idempotency_key":"k1"}`, command, workerJobTip)
	}
	const jobs, job = "/v1/items/wi_1/jobs", "/v1/items/wi_1/jobs/flow-wi_1-1"
	for _, tc := range []struct {
		user, method, path, body string
		status                   int
		contains                 string
	}{
		{"lead", "POST", jobs, run("spa_1"), 403, "own worker"},
		{"reader", "POST", jobs, run("spa_1"), 403, "lacks"},
		{"alpha-dev", "POST", jobs, run("spa_0"), 403, "FLOW_SPAWN_ATTEMPT_ID"},
		{"alpha-dev", "POST", jobs, `{"commands":[],"commit":"x","spawn_attempt_id":"spa_1"}`, 400, "at least one command"},
		{"alpha-dev", "POST", jobs, `{"commands":"make"}`, 400, "RunWorkerJobRequest"},
		{"alpha-dev", "POST", jobs, keyed("make"), 201, `"profile":"go"`},
		{"alpha-dev", "POST", jobs, keyed("make"), 201, `"job_id":"flow-wi_1-1"`},
		{"alpha-dev", "POST", jobs, keyed("make all"), 409, "idempotency_key"},
		{"reader", "GET", jobs, "", 200, `{"jobs":[{"job_id":"flow-wi_1-1"`},
		{"alpha-dev", "POST", jobs, run("spa_1"), 201, `"job_id":"flow-wi_1-2"`},
		{"reader", "GET", jobs, "", 200, `"job_id":"flow-wi_1-1"`},
		{"mallory", "GET", jobs, "", 403, ""},
		{"mallory", "GET", job, "", 403, ""},
		{"mallory", "GET", job + "/log", "", 403, ""},
		{"mallory", "GET", job + "/artifact?name=out/a+b.html", "", 403, ""},
		{"reader", "GET", job + "?wait_seconds=5", "", 200, `"succeeded":true,`},
		{"reader", "GET", job, "", 200, `"artifacts":[{"name":"out/a b.html","bytes":"4","sha256":"ff"}]`},
		{"reader", "GET", job, "", 200, `"artifacts_known":true`},
		{"reader", "GET", job + "?wait_seconds=51", "", 422, ""},
		{"reader", "GET", "/v1/items/wi_1/jobs/flow-wi_1-9", "", 404, ""},
		{"reader", "GET", job + "/log?tail=7", "", 200, "flow-wi_1-1 last 7"},
		{"reader", "GET", job + "/log?step=none", "", 404, "no output"},
		{"reader", "GET", job + "/log?step=refused", "", 502, ""},
		{"reader", "GET", job + "/artifact?name=nope", "", 404, ""},
		{"reader", "GET", job + "/artifact?name=out/a+b.html", "", 200, "<b/>"},
	} {
		rec := do(tc.user, tc.method, tc.path, tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.contains) {
			t.Errorf("%s %s %s: %d %s", tc.user, tc.method, tc.path, rec.Code, rec.Body)
		}
		if strings.Contains(tc.path, "a+b.html") && rec.Code == 200 {
			h := rec.Header()
			if h.Get("Content-Type") != "application/octet-stream" || h.Get("Content-Disposition") != "attachment" || h.Get(ArtifactSHA256Header) != "ff" {
				t.Errorf("artifact headers = %v", h)
			}
		}
	}
}

func TestWorkerJobs_MCP(t *testing.T) {
	_, tools := newWorkerJobsServer(t)
	call := func(user, name string, args map[string]any) (string, bool) {
		t.Helper()
		tool := tools.GetTool(name)
		if tool == nil {
			t.Fatalf("no tool %s", name)
		}
		res, err := tool.Handler(asUser(context.Background(), user), mcp.CallToolRequest{Params: mcp.CallToolParams{Name: name, Arguments: args}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(mcp.TextContent).Text, res.IsError
	}
	run := map[string]any{"id": "wi_1", "commands": []any{"make"}, "commit": workerJobTip, "spawn_attempt_id": "spa_1", "env": map[string]any{"A": "1"}}
	if out, failed := call("lead", "run_worker_job", run); !failed {
		t.Fatalf("run as lead = %s", out)
	}
	if out, failed := call("alpha-dev", "run_worker_job", run); failed || !strings.Contains(out, "flow-wi_1-1") {
		t.Fatalf("run = %s", out)
	}
	run["idempotency_key"] = "k"
	for range 2 {
		if out, failed := call("alpha-dev", "run_worker_job", run); failed || !strings.Contains(out, "flow-wi_1-2") {
			t.Fatalf("run with a key = %s", out)
		}
	}
	run["env"] = map[string]any{"A": 1}
	if out, failed := call("alpha-dev", "run_worker_job", run); !failed || !strings.Contains(out, "strings") {
		t.Fatalf("run with a number in env = %s", out)
	}
	job := map[string]any{"id": "wi_1", "job_id": "flow-wi_1-1", "wait_seconds": 1, "tail": 3}
	for name, want := range map[string]string{"get_worker_job": `"succeeded":true`, "list_worker_jobs": "flow-wi_1-1", "get_worker_job_log": "last 3"} {
		if out, failed := call("reader", name, job); failed || !strings.Contains(out, want) {
			t.Errorf("%s = %s", name, out)
		}
		if out, failed := call("mallory", name, job); !failed {
			t.Errorf("%s as mallory = %s", name, out)
		}
	}
}
