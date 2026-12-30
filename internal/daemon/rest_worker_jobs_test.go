// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
	return &domain.NexusJobStatus{ID: id, State: "done", Error: "s3cret", Build: true, ArtifactsCollected: true, HiveProjectID: "prj_hive", Attempt: 1,
		Artifacts: []domain.NexusArtifact{{Name: "out/a b.html", Bytes: 4, SHA256: "ff"}}}
}
func (n jobNexus) SubmitJob(_ context.Context, spec json.RawMessage) (*domain.NexusJobStatus, error) {
	var doc struct {
		ID string `json:"id"`
	}
	err := json.Unmarshal(spec, &doc)
	return &domain.NexusJobStatus{ID: doc.ID, State: "pending", Build: true, HiveProjectID: "prj_hive", Attempt: 1}, err
}
func (n jobNexus) GetJob(_ context.Context, id string) (*domain.NexusJobStatus, error) {
	return n.status(id), nil
}
func (n jobNexus) CancelJob(_ context.Context, id string) (*domain.NexusJobStatus, error) {
	st := n.status(id)
	st.State, st.Artifacts, st.ArtifactsCollected = domain.NexusJobCancelled, nil, false
	return st, nil
}
func (jobNexus) ReplayWebhook(context.Context, string, string) (int, error) { return 0, nil }
func (jobNexus) JobRemoteDevices(context.Context, string) ([]domain.RemoteDeviceLease, error) {
	return nil, nil
}

func (jobNexus) OpenArtifact(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("<b/>")), nil
}

// Nexus lets only the agent alpha-lead and the person usr-lead read jobs of
// prj_hive.
func (jobNexus) check(r domain.DelegatedJobRead) error {
	agent := domain.JobViewer{Agent: true, Issuer: flowauth.AgentIssuer, Subject: "alpha-lead"}
	person := domain.JobViewer{Issuer: "https://id.example", Subject: "usr-lead"}
	if r.Viewer != agent && r.Viewer != person || r.HiveProjectID != "prj_hive" || r.Attempt != 1 || r.WorkItemID != "wi_1" || r.InstanceID != "ins_1" {
		return domain.ErrPermissionDenied
	}
	return nil
}
func (n jobNexus) ReadJobFor(_ context.Context, r domain.DelegatedJobRead) (json.RawMessage, error) {
	return json.RawMessage(`{"id":"` + r.JobID + `","error":"s3cret"}`), n.check(r)
}
func (n jobNexus) StepLogFor(_ context.Context, r domain.DelegatedJobRead, step string, tail int) (*domain.NexusStepLog, error) {
	return &domain.NexusStepLog{Text: fmt.Sprintf("%s %s %d\n", r.JobID, step, tail), Truncated: true}, n.check(r)
}
func (n jobNexus) ArtifactLinkFor(_ context.Context, r domain.DelegatedJobRead, name string) (*domain.NexusArtifactLink, error) {
	return &domain.NexusArtifactLink{Name: name, SHA256: "ff", Bytes: 4, URL: "https://storage.example/x?sig=1", ExpiresAt: time.Unix(4e9, 0)}, n.check(r)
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
		{"project": "alpha", "principals": ["alpha-dev", "lead", "alpha-lead", "usr-lead"], "capabilities": ["work_item:read", "work_item:write"]},
		{"project": "alpha", "principals": ["reader"], "capabilities": ["work_item:read"]}
	]}`), 0o600))
	pol, err := policy.NewReloader(ctx, path, time.Second)
	must(err)
	t.Cleanup(pol.Close)
	authz := NewAuthzService(store, pol).WithKnownPrincipals(agentDirectory{"alpha-lead", "alpha-dev"}, nil)
	reg := domain.NewForgeRegistry()
	reg.Register(tipForge{})
	svc := workflow.New(store, nil, evaluators.New()).WithNexus(jobNexus{}, "wh_1").WithHiveProjects(map[string]string{"prj_alpha": "prj_hive"}).WithForges(reg)

	mux := http.NewServeMux()
	registerWorkerJobRoutes(humago.New(mux, huma.DefaultConfig("test", "1")), svc, authz)
	tools := server.NewMCPServer("test", "1")
	RegisterTools(tools, MCPDeps{Store: store, Svc: svc, Authz: authz})
	return mux, tools
}

type agentDirectory []string

func (d agentDirectory) ListPrincipals(context.Context) ([]domain.Principal, error) {
	var out []domain.Principal
	for _, id := range d {
		out = append(out, domain.Principal{Kind: "agent", Principal: id, Enabled: true})
	}
	return out, nil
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
	const jobs, job, second = "/v1/items/wi_1/jobs", "/v1/items/wi_1/jobs/flow-wi_1-1", "/v1/items/wi_1/jobs/flow-wi_1-2"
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
		{"alpha-dev", "POST", jobs, keyed("make"), 201, `"state":"pending"`},
		{"alpha-dev", "POST", jobs, keyed("make"), 201, `"job_id":"flow-wi_1-1"`},
		{"alpha-dev", "POST", jobs, keyed("make all"), 409, "idempotency_key"},
		{"reader", "GET", jobs, "", 200, `{"jobs":[{"job_id":"flow-wi_1-1"`},
		{"alpha-dev", "POST", jobs, run("spa_1"), 201, `"job_id":"flow-wi_1-2"`},
		{"reader", "GET", jobs, "", 200, `"job_id":"flow-wi_1-1"`},
		{"mallory", "GET", jobs, "", 403, ""},
		{"reader", "POST", second + "/cancel?spawn_attempt_id=spa_1", "", 403, "lacks"},
		{"lead", "POST", second + "/cancel?spawn_attempt_id=spa_1", "", 403, "own worker"},
		{"alpha-dev", "POST", second + "/cancel?spawn_attempt_id=spa_0", "", 403, "FLOW_SPAWN_ATTEMPT_ID"},
		{"alpha-dev", "POST", second + "/cancel", "", 422, "spawn_attempt_id"},
		{"alpha-dev", "POST", jobs + "/flow-wi_1-9/cancel?spawn_attempt_id=spa_1", "", 404, ""},
		{"alpha-dev", "POST", second + "/cancel?spawn_attempt_id=spa_1", "", 200, `"state":"cancelled","ended":true`},
		{"alpha-dev", "POST", second + "/cancel?spawn_attempt_id=spa_1", "", 200, `"state":"cancelled"`},
		{"mallory", "GET", job, "", 403, ""},
		{"mallory", "GET", job + "/log", "", 403, ""},
		{"mallory", "GET", job + "/artifact?name=out/a+b.html", "", 403, ""},
		{"reader", "GET", job + "?wait_seconds=5", "", 200, `"succeeded":true,`},
		{"reader", "GET", job + "?wait_seconds=51", "", 422, ""},
		{"reader", "GET", "/v1/items/wi_1/jobs/flow-wi_1-9", "", 404, ""},
		{"reader", "GET", job + "/details", "", 403, ""},
		{"reader", "GET", job + "/log?tail=7", "", 403, ""},
		{"reader", "GET", job + "/artifact?name=out/a+b.html", "", 403, ""},
	} {
		rec := do(tc.user, tc.method, tc.path, tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.contains) {
			t.Errorf("%s %s %s: %d %s", tc.user, tc.method, tc.path, rec.Code, rec.Body)
		}
		for _, hidden := range []string{"s3cret", "artifacts", "a b.html", workerJobTip, "profile", "url"} {
			if (tc.method == "GET" || strings.Contains(tc.path, "/cancel")) && strings.Contains(rec.Body.String(), hidden) {
				t.Errorf("%s %s shows %q: %s", tc.user, tc.path, hidden, rec.Body)
			}
		}
	}
}

// TestJobDetails_Viewers: Nexus is asked for the verified caller, and a
// credential that it can't be told all about is refused.
func TestJobDetails_Viewers(t *testing.T) {
	mux, _ := newWorkerJobsServer(t)
	get := func(id flowauth.Identity, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req.WithContext(flowauth.ContextWithIdentity(req.Context(), id)))
		return rec
	}
	key := flowauth.Identity{Subject: "alpha-lead", Username: "alpha-lead", AuthMethod: "key", AgentKey: true}
	cert := flowauth.Identity{Subject: "alpha-lead", Username: "alpha-lead", AuthMethod: "mtls"}
	person := flowauth.Identity{Issuer: "https://id.example", Subject: "usr-lead", Username: "usr-lead", AuthMethod: "oidc"}
	with := func(id flowauth.Identity, change func(*flowauth.Identity)) flowauth.Identity {
		change(&id)
		return id
	}
	if rec := get(flowauth.Identity{Subject: "alpha-dev", Username: "alpha-dev", AuthMethod: "mtls"}, "POST", "/v1/items/wi_1/jobs",
		fmt.Sprintf(`{"commands":["make"],"commit":%q,"spawn_attempt_id":"spa_1"}`, workerJobTip)); rec.Code != 201 {
		t.Fatalf("run: %d %s", rec.Code, rec.Body)
	}
	const job = "/v1/items/wi_1/jobs/flow-wi_1-1"
	want := map[string]string{"/details": `"error":"s3cret"`, "/log?tail=7": "flow-wi_1-1 last 7", "/artifact?name=a": `"url":"https://storage.example/x?sig=1"`}
	for name, tc := range map[string]struct {
		id     flowauth.Identity
		status int
	}{
		"agent with a certificate": {cert, 200},
		"agent with its key":       {key, 200},
		"person":                   {person, 200},
		"the job's own worker":     {with(cert, func(id *flowauth.Identity) { id.Subject, id.Username = "alpha-dev", "alpha-dev" }), 403},
		"project key":              {with(key, func(id *flowauth.Identity) { id.Project = "alpha" }), 403},
		"a person's key":           {with(key, func(id *flowauth.Identity) { id.AgentKey = false }), 403},
		"restricted scope":         {with(key, func(id *flowauth.Identity) { id.RestrictedScope = "x" }), 403},
		"restricted person":        {with(person, func(id *flowauth.Identity) { id.RestrictedScope = "x" }), 403},
		"external":                 {with(person, func(id *flowauth.Identity) { id.External = true }), 403},
		"no issuer":                {with(person, func(id *flowauth.Identity) { id.Issuer = "" }), 403},
		"another issuer":           {with(person, func(id *flowauth.Identity) { id.Issuer = "https://evil.example" }), 403},
		"agent with a token":       {with(person, func(id *flowauth.Identity) { id.Agent = true }), 403},
		"agent issuer in a token":  {with(person, func(id *flowauth.Identity) { id.Issuer = flowauth.AgentIssuer }), 403},
		"unknown agent":            {with(cert, func(id *flowauth.Identity) { id.Subject, id.Username = "lead", "lead" }), 403},
	} {
		for path, text := range want {
			rec := get(tc.id, "GET", job+path, "")
			if rec.Code != tc.status || tc.status == 200 && (!strings.Contains(rec.Body.String(), text) || rec.Header().Get("Cache-Control") != "no-store") {
				t.Errorf("%s %s: %d %s", name, path, rec.Code, rec.Body)
			}
			if tc.status != 200 && strings.Contains(rec.Body.String(), "s3cret") {
				t.Errorf("%s %s shows the job: %s", name, path, rec.Body)
			}
		}
	}
	if rec := get(key, "GET", "/v1/items/wi_2/jobs/flow-wi_1-1/details", ""); rec.Code == 200 {
		t.Errorf("job through another item: %s", rec.Body)
	}
}

// TestJobViewer_DisabledAgent: an agent that Hive no longer marks as active is
// refused before Nexus is asked.
func TestJobViewer_DisabledAgent(t *testing.T) {
	ctx := flowauth.ContextWithIdentity(context.Background(), flowauth.Identity{Subject: "alpha-lead", Username: "alpha-lead", AuthMethod: "mtls"})
	for _, enabled := range []bool{true, false} {
		dir := principalList{{Kind: "agent", Principal: "alpha-lead", Enabled: enabled}}
		viewer, err := NewAuthzService(nil, nil).WithKnownPrincipals(dir, nil).jobViewer(ctx)
		if enabled && (err != nil || !viewer.Agent || viewer.Subject != "alpha-lead") {
			t.Errorf("active agent: %+v, %v", viewer, err)
		}
		if !enabled && (!errors.Is(err, domain.ErrMissingRight) || viewer != domain.JobViewer{}) {
			t.Errorf("disabled agent: %+v, %v", viewer, err)
		}
	}
}

type principalList []domain.Principal

func (l principalList) ListPrincipals(context.Context) ([]domain.Principal, error) { return l, nil }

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
	stop := map[string]any{"id": "wi_1", "job_id": "flow-wi_1-2", "spawn_attempt_id": "spa_1"}
	for _, user := range []string{"lead", "reader", "mallory"} {
		if out, failed := call(user, "cancel_worker_job", stop); !failed {
			t.Errorf("cancel as %s = %s", user, out)
		}
	}
	if out, failed := call("alpha-dev", "cancel_worker_job", map[string]any{"id": "wi_1", "job_id": "flow-wi_1-2"}); !failed || !strings.Contains(out, "FLOW_SPAWN_ATTEMPT_ID") {
		t.Errorf("cancel without an attempt = %s", out)
	}
	if out, failed := call("alpha-dev", "cancel_worker_job", stop); failed || !strings.Contains(out, `"state":"cancelled"`) {
		t.Errorf("cancel = %s", out)
	}
	run["env"] = map[string]any{"A": 1}
	if out, failed := call("alpha-dev", "run_worker_job", run); !failed || !strings.Contains(out, "strings") {
		t.Fatalf("run with a number in env = %s", out)
	}
	job := map[string]any{"id": "wi_1", "job_id": "flow-wi_1-1", "wait_seconds": 1, "tail": 3}
	for name, want := range map[string]string{"get_worker_job": `"succeeded":true`, "list_worker_jobs": "flow-wi_1-1"} {
		if out, failed := call("reader", name, job); failed || !strings.Contains(out, want) {
			t.Errorf("%s = %s", name, out)
		}
		if out, failed := call("mallory", name, job); !failed {
			t.Errorf("%s as mallory = %s", name, out)
		}
	}
	job["name"] = "a"
	for name, want := range map[string]string{"get_worker_job_details": "s3cret", "get_worker_job_log": "last 3", "get_worker_job_artifact_link": "sig=1"} {
		if out, failed := call("reader", name, job); !failed || strings.Contains(out, want) {
			t.Errorf("%s as reader = %s", name, out)
		}
		lead := flowauth.ContextWithIdentity(context.Background(), flowauth.Identity{Subject: "alpha-lead", Username: "alpha-lead", AuthMethod: "mtls"})
		res, err := tools.GetTool(name).Handler(lead, mcp.CallToolRequest{Params: mcp.CallToolParams{Name: name, Arguments: job}})
		if err != nil || res.IsError || !strings.Contains(res.Content[0].(mcp.TextContent).Text, want) {
			t.Errorf("%s as lead = %+v, %v", name, res, err)
		}
	}
}
