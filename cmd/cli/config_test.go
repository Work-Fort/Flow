// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeConfigFlow serves the read endpoints config export/plan use and
// records every request.
func fakeConfigFlow(t *testing.T, policyStatus int) (*httptest.Server, *[]string) {
	t.Helper()
	return fakeConfigFlowWithProject(t, policyStatus, "")
}

// fakeConfigFlowWithProject is fakeConfigFlow with an instance of projectID.
func fakeConfigFlowWithProject(t *testing.T, policyStatus int, projectID string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method != http.MethodGet {
			http.Error(w, `{"detail":"read-only test server"}`, http.StatusMethodNotAllowed)
			return
		}
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/v1/vocabularies":
			write([]map[string]any{{"id": "voc_1", "key": "sdlc", "name": "SDLC"}})
		case "/v1/templates":
			write([]map[string]any{
				{"id": "tpl_builtin_access_request", "key": "access-request", "name": "Access Request"},
				{"id": "tpl_1", "key": "feature", "name": "Feature"},
			})
		case "/v1/templates/tpl_1":
			write(map[string]any{"id": "tpl_1", "key": "feature", "name": "Feature",
				"steps":       []map[string]any{{"id": "stp_1", "key": "todo", "name": "To Do", "type": "task", "position": 0}},
				"transitions": []map[string]any{}})
		case "/v1/projects":
			write([]map[string]any{{"id": "prj_1", "key": "flow", "name": "Flow", "channel_name": "flow", "vocabulary_id": "voc_1"}})
		case "/v1/instances":
			write([]map[string]any{{"id": "ins_1", "key": "ar", "name": "AR", "template_id": "tpl_builtin_access_request", "team_id": "t", "status": "active"}})
		case "/v1/instances/ins_1":
			write(map[string]any{"id": "ins_1", "key": "ar", "name": "AR", "template_id": "tpl_builtin_access_request", "team_id": "t", "status": "active", "project_id": projectID})
		case "/v1/policy":
			if policyStatus != http.StatusOK {
				http.Error(w, `{"detail":"forbidden"}`, policyStatus)
				return
			}
			write(map[string]any{"revision": 1, "groups": map[string]any{}, "flow": []map[string]any{
				{"id": "polr_1", "project": "prj_1", "principals": []string{"kaz"}, "capabilities": []string{"*"}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func assertReadOnly(t *testing.T, seen []string) {
	t.Helper()
	for _, s := range seen {
		if !strings.HasPrefix(s, "GET ") {
			t.Errorf("config command made a write call: %s", s)
		}
	}
}

func TestCLI_ConfigExportAndPlan(t *testing.T) {
	srv, seen := fakeConfigFlow(t, http.StatusOK)
	dir := t.TempDir()
	tokFile := filepath.Join(dir, "token")
	_ = os.WriteFile(tokFile, []byte("flk_tok"), 0o600)
	out := filepath.Join(dir, "cfg", "flow.yaml")

	root := newTestRoot(t, srv.URL, tokFile)
	root.SetArgs([]string{"config", "export", "--out", out})
	if err := root.Execute(); err != nil {
		t.Fatalf("export: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"key: feature", "project_key: flow", "template: access-request"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("export lacks %q:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "key: access-request") {
		t.Errorf("export contains the built-in template:\n%s", data)
	}

	// Plan of the export: no changes, also with --detailed-exitcode.
	var buf bytes.Buffer
	root = newTestRoot(t, srv.URL, tokFile)
	root.SetOut(&buf)
	root.SetArgs([]string{"config", "plan", "-f", out, "--detailed-exitcode"})
	if err := root.Execute(); err != nil {
		t.Fatalf("plan: %v\n%s", err, buf.String())
	}
	if !strings.Contains(buf.String(), "No changes") {
		t.Errorf("plan output: %s", buf.String())
	}

	// A change: exit code 2 with --detailed-exitcode, JSON output.
	changed := filepath.Join(dir, "changed.yaml")
	_ = os.WriteFile(changed, []byte(strings.Replace(string(data), "name: To Do", "name: Backlog", 1)), 0o644)
	buf.Reset()
	root = newTestRoot(t, srv.URL, tokFile)
	root.SetOut(&buf)
	root.SetArgs([]string{"config", "plan", "-f", changed, "--json", "--detailed-exitcode"})
	err = root.Execute()
	var exit *ExitCodeError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("err = %v, want exit code 2", err)
	}
	var plan struct {
		Actions []struct {
			Kind, Key, Op string
			Changes       []struct{ Path string }
		}
		Summary struct{ Update int }
	}
	if err := json.Unmarshal(buf.Bytes(), &plan); err != nil {
		t.Fatalf("plan JSON: %v\n%s", err, buf.String())
	}
	if plan.Summary.Update != 1 || plan.Actions[0].Key != "feature" || plan.Actions[0].Changes[0].Path != "steps.todo.name" {
		t.Errorf("plan = %+v", plan)
	}

	assertReadOnly(t, *seen)
}

func TestCLI_ConfigPolicyForbidden(t *testing.T) {
	srv, seen := fakeConfigFlow(t, http.StatusForbidden)
	dir := t.TempDir()
	tokFile := filepath.Join(dir, "token")
	_ = os.WriteFile(tokFile, []byte("flk_tok"), 0o600)

	var out, errOut bytes.Buffer
	root := newTestRoot(t, srv.URL, tokFile)
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"config", "export", "--format", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("export: %v", err)
	}
	if !strings.Contains(errOut.String(), "policy left out") || strings.Contains(out.String(), `"policy"`) {
		t.Errorf("stdout=%s stderr=%s", out.String(), errOut.String())
	}

	root = newTestRoot(t, srv.URL, tokFile)
	root.SetOut(&out)
	root.SetArgs([]string{"config", "export", "--include-policy"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "policy:read") {
		t.Fatalf("--include-policy: err = %v", err)
	}

	// Plan of a file declaring a policy needs to read it.
	cfg := filepath.Join(dir, "p.yaml")
	_ = os.WriteFile(cfg, []byte("policy: {rules: [{project: '*', principals: [kaz], capabilities: ['*']}]}\n"), 0o644)
	root = newTestRoot(t, srv.URL, tokFile)
	root.SetOut(&out)
	root.SetArgs([]string{"config", "plan", "-f", cfg})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "policy:read") {
		t.Fatalf("plan with policy: err = %v", err)
	}

	root = newTestRoot(t, srv.URL, tokFile)
	root.SetArgs([]string{"config", "export", "--include-policy", "--skip-policy"})
	if err := root.Execute(); err == nil {
		t.Fatal("mutually exclusive flags accepted")
	}
	assertReadOnly(t, *seen)
}

// An instance of a project that does not exist is exported with the project's
// ID; only --strict makes that an exit status.
func TestCLI_ConfigExportBadReference(t *testing.T) {
	srv, seen := fakeConfigFlowWithProject(t, http.StatusOK, "prj_gone")
	tokFile := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(tokFile, []byte("flk_tok"), 0o600)
	for _, strict := range []bool{false, true} {
		var out, errOut bytes.Buffer
		root := newTestRoot(t, srv.URL, tokFile)
		root.SetOut(&out)
		root.SetErr(&errOut)
		args := []string{"config", "export"}
		if strict {
			args = append(args, "--strict")
		}
		root.SetArgs(args)
		err := root.Execute()
		var exit *ExitCodeError
		if strict != (errors.As(err, &exit) && exit.ExitCode() == 1) || (!strict && err != nil) {
			t.Errorf("strict=%v: err = %v", strict, err)
		}
		if !strings.Contains(errOut.String(), `instance "ar": project: project prj_gone not found`) {
			t.Errorf("strict=%v: stderr = %s", strict, errOut.String())
		}
		for _, want := range []string{"project: prj_gone", "unresolved:", "key: feature"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("strict=%v: export lacks %q:\n%s", strict, want, out.String())
			}
		}
	}
	assertReadOnly(t, *seen)
}
