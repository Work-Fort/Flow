// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"net/http/httptest"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func runFlowCLI(t *testing.T, binPath, workDir, xdgDir string, envVars []string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Dir = workDir
	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + xdgDir,
		"XDG_CONFIG_HOME=" + filepath.Join(xdgDir, "config"),
		"XDG_STATE_HOME=" + filepath.Join(xdgDir, "state"),
	}
	cmd.Env = append(baseEnv, envVars...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("exec %v: %v", args, err)
		}
	}
	return exitCode, stdout.String(), stderr.String()
}

func signGitHubWebhook(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func postRawWebhook(t *testing.T, url, signature, event string, payload []byte) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	if signature != "" {
		req.Header.Set("X-Hub-Signature-256", signature)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestV011_CLISkillsAndAccessRequestSelfApprovalGuard(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	binPath := env.Daemon.Binary()
	aliceTok := env.Daemon.SignJWT("usr-alice", "alice", "Alice", "user")
	bobTok := env.Daemon.SignJWT("usr-bob", "bob", "Bob", "user")

	tmpRoot := t.TempDir()
	xdgDir := filepath.Join(tmpRoot, "xdg")
	repoDir := filepath.Join(tmpRoot, "repo")
	nestedDir := filepath.Join(repoDir, "services", "api")
	if err := os.MkdirAll(filepath.Join(repoDir, ".flow"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nestedDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(xdgDir, 0o750); err != nil {
		t.Fatal(err)
	}

	flowCfg := fmt.Sprintf("url: %s\n", env.Daemon.BaseURL())
	if err := os.WriteFile(filepath.Join(repoDir, ".flow", "config.yaml"), []byte(flowCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	aliceTokFile := filepath.Join(tmpRoot, "alice.tok")
	bobTokFile := filepath.Join(tmpRoot, "bob.tok")
	if err := os.WriteFile(aliceTokFile, []byte(aliceTok), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bobTokFile, []byte(bobTok), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Embedded skills: list + show work offline via the compiled binary.
	code, out, errOut := runFlowCLI(t, binPath, nestedDir, xdgDir, nil, "skills", "list", "--json")
	if code != 0 {
		t.Fatalf("skills list exited %d: stderr=%s", code, errOut)
	}
	for _, skill := range []string{"flow-cli", "flow-access", "flow-nexus-jobs", "flow-sdlc", "flow-web-bundles"} {
		if !strings.Contains(out, skill) {
			t.Fatalf("skills list missing %q: %s", skill, out)
		}
	}

	code, out, errOut = runFlowCLI(t, binPath, nestedDir, xdgDir, nil, "skills", "show", "flow-access")
	if code != 0 || !strings.Contains(out, "access") {
		t.Fatalf("skills show flow-access failed (code=%d): stderr=%s stdout=%s", code, errOut, out)
	}

	// 2. Create project via REST so access-request audit events bind to a project.
	cAlice := harness.NewClient(env.Daemon.BaseURL(), aliceTok)
	var prj struct {
		ID string `json:"id"`
	}
	if status, body, err := cAlice.PostJSON("/v1/projects", map[string]any{
		"name": "acme-demo", "channel_name": "#acme-demo",
	}, &prj); err != nil || status != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s err=%v", status, body, err)
	}

	// 3. Submit access request from nested subdir relying on .flow/config.yaml walk-up + FLOW_TOKEN_FILE.
	code, out, errOut = runFlowCLI(t, binPath, nestedDir, xdgDir,
		[]string{"FLOW_TOKEN_FILE=" + aliceTokFile},
		"access", "request",
		"--project", prj.ID,
		"--target-repo", "github.com/acme/demo",
		"--scope", "write",
		"--ttl-hours", "8",
		"--justification", "Deploy v0.11.0 hotfix",
		"--json",
	)
	if code != 0 {
		t.Fatalf("access request exited %d: stderr=%s stdout=%s", code, errOut, out)
	}
	var item struct {
		ID            string `json:"id"`
		InstanceID    string `json:"instance_id"`
		CurrentStepID string `json:"current_step_id"`
	}
	if err := json.Unmarshal([]byte(out), &item); err != nil {
		t.Fatalf("unmarshal access request item: %v (raw=%s)", err, out)
	}
	if item.CurrentStepID != "stp_ar_approval" {
		t.Fatalf("CurrentStepID = %q, want stp_ar_approval", item.CurrentStepID)
	}

	// 4. Requester (Alice) self-approval MUST fail (403 Forbidden).
	code, _, errOut = runFlowCLI(t, binPath, nestedDir, xdgDir,
		[]string{"FLOW_TOKEN_FILE=" + aliceTokFile},
		"access", "approve", item.ID, "--comment", "self approve",
	)
	if code == 0 {
		t.Fatalf("expected self-approval to fail, but exited 0")
	}
	if !strings.Contains(errOut, "403") {
		t.Fatalf("expected HTTP 403 in self-approval stderr, got: %s", errOut)
	}

	// 5. Independent reviewer (Bob) approves via --token-file flag.
	code, out, errOut = runFlowCLI(t, binPath, nestedDir, xdgDir,
		nil,
		"access", "approve", item.ID,
		"--token-file", bobTokFile,
		"--comment", "Approved by owner",
		"--json",
	)
	if code != 0 {
		t.Fatalf("bob access approve exited %d: stderr=%s stdout=%s", code, errOut, out)
	}
	if err := json.Unmarshal([]byte(out), &item); err != nil {
		t.Fatalf("unmarshal approved item: %v", err)
	}
	if item.CurrentStepID != "stp_ar_approved" {
		t.Fatalf("CurrentStepID = %q, want stp_ar_approved", item.CurrentStepID)
	}

	// 6. Verify persistent audit event recorded the approval.
	var auditResp struct {
		Events []struct {
			Type    string `json:"type"`
			AgentID string `json:"agent_id"`
			Project string `json:"project"`
		} `json:"events"`
	}
	if status, body, err := cAlice.GetJSON("/v1/audit?project_id=acme-demo&limit=50", &auditResp); err != nil || status != http.StatusOK {
		t.Fatalf("GET /v1/audit: status=%d body=%s err=%v", status, body, err)
	}
	var sawApproved bool
	for _, ev := range auditResp.Events {
		if ev.Type == "access_request_approved" && ev.AgentID == "bob" {
			sawApproved = true
		}
	}
	if !sawApproved {
		t.Fatalf("expected access_request_approved audit event for bob, got %+v", auditResp.Events)
	}
}

func TestV011_DualForgeSDLC_WebhookAndSync(t *testing.T) {
	var publishCalls atomic.Int32
	var prCounter atomic.Int32
	var closeIssueCalls atomic.Int32
	var pr77Merged atomic.Bool
	var pr77Closed atomic.Bool
	var pr78Merged atomic.Bool
	var pr78Closed atomic.Bool

	repo := harness.NewGitRepo(t, "acme/app")
	gitHandler := repo.Handler(t)
	// Flow reads, merges and closes PRs through Combine's upstream PR API,
	// served here from the GitHub fake.
	var githubURL atomic.Value
	combineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if harness.ServeUpstreamPRsViaGitHub(w, r, func() string { return githubURL.Load().(string) }) {
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/acme/app/upstream/publish" {
			publishCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"branch":          "feat/v011",
				"commit":          "abc1234",
				"upstream_branch": "feat/v011",
				"upstream_url":    "https://github.com/acme/app.git",
			})
			return
		}
		gitHandler.ServeHTTP(w, r)
	}))
	defer combineSrv.Close()

	githubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/pulls":
			num := 76 + int(prCounter.Add(1))
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   num,
				"title":    "Add feature",
				"state":    "open",
				"merged":   false,
				"html_url": fmt.Sprintf("https://github.com/acme/app/pull/%d", num),
				"head":     map[string]any{"ref": "feat/v011", "sha": "abc1234"},
				"base":     map[string]any{"ref": "master"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls/77":
			state := "open"
			if pr77Closed.Load() {
				state = "closed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 77, "title": "Add feature", "state": state, "merged": pr77Merged.Load(),
				"html_url": "https://github.com/acme/app/pull/77",
				"head":     map[string]any{"ref": "feat/v011", "sha": "abc1234"},
				"base":     map[string]any{"ref": "master"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls/78":
			state := "open"
			if pr78Closed.Load() {
				state = "closed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 78, "title": "Add feature 2", "state": state, "merged": pr78Merged.Load(),
				"html_url": "https://github.com/acme/app/pull/78",
				"head":     map[string]any{"ref": "feat/v011-sync", "sha": "abc1234"},
				"base":     map[string]any{"ref": "master"},
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/acme/app/issues/"):
			closeIssueCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 10, "state": "closed"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer githubSrv.Close()
	githubURL.Store(githubSrv.URL)

	secDir := t.TempDir()
	combTokFile := filepath.Join(secDir, "combine.tok")
	ghTokFile := filepath.Join(secDir, "github.tok")
	ghSecretFile := filepath.Join(secDir, "github.wh")
	const ghWebhookSecret = "e2e-github-hmac-secret"
	if err := os.WriteFile(combTokFile, []byte("cb-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ghTokFile, []byte("gh-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ghSecretFile, []byte(ghWebhookSecret), 0o600); err != nil {
		t.Fatal(err)
	}

	env := harness.NewEnv(t, harness.WithEnvExtraArgs(
		"--combine-url", combineSrv.URL,
		"--combine-token-file", combTokFile,
		"--github-api-url", githubSrv.URL,
		"--github-token-file", ghTokFile,
		"--github-webhook-secret-file", ghSecretFile,
	))
	defer env.Cleanup(t)

	tok := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	reviewerTok := env.Daemon.SignJWT("usr-rev", "reviewer", "Reviewer", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), tok)
	cRev := harness.NewClient(env.Daemon.BaseURL(), reviewerTok)

	// 1. Create dual-forge SDLC workflow instance.
	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc",
		"team_id":     "team-eng",
		"name":        "dual-forge",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master", "auto_close_on_pr_merge": true}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create dual-forge instance: status=%d body=%s err=%v", status, body, err)
	}

	// Helper to advance an item to GitHub PR Open via Publish Gate approval.
	createAndPublish := func(title, branch string, issue int) string {
		repo.Branch(t, branch, true)
		var item struct {
			ID            string `json:"id"`
			CurrentStepID string `json:"current_step_id"`
		}
		if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
			"title":  title,
			"fields": map[string]any{"combine_branch": branch, "github_issue_number": issue},
		}, &item); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
		}
		for _, trID := range []string{"trn_df_start", "trn_df_review", "trn_df_gate"} {
			if status, body, err := c.PostJSON("/v1/items/"+item.ID+"/transition", map[string]any{
				"transition_id": trID,
			}, &item); err != nil || status != http.StatusOK {
				t.Fatalf("transition %s: status=%d body=%s err=%v", trID, status, body, err)
			}
		}
		if status, body, err := cRev.PostJSON("/v1/items/"+item.ID+"/approve", map[string]any{
			"comment": "Ship to GitHub",
		}, &item); err != nil || status != http.StatusOK {
			t.Fatalf("approve publish gate: status=%d body=%s err=%v", status, body, err)
		}
		if item.CurrentStepID != "stp_df_github_pr_open" {
			t.Fatalf("after publish approve CurrentStepID = %q, want stp_df_github_pr_open", item.CurrentStepID)
		}
		return item.ID
	}

	// 2. First item -> PR #77 -> closed WITHOUT merge must stay open via sync.
	item1ID := createAndPublish("Implement v0.11 CLI", "feat/v011", 10)
	if publishCalls.Load() != 1 {
		t.Fatalf("combine publish calls = %d, want 1", publishCalls.Load())
	}

	pr77Closed.Store(true)
	pr77Merged.Store(false)
	var unmergedSync struct {
		Transitioned bool `json:"transitioned"`
		WorkItem     struct {
			CurrentStepID string `json:"current_step_id"`
		} `json:"work_item"`
	}
	if status, body, err := c.PostJSON("/v1/items/"+item1ID+"/sync", nil, &unmergedSync); err != nil || status != http.StatusOK {
		t.Fatalf("sync unmerged PR: status=%d body=%s err=%v", status, body, err)
	}
	if unmergedSync.Transitioned || unmergedSync.WorkItem.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("expected unmerged PR sync to remain open, got %+v", unmergedSync)
	}

	// 3. GitHub webhook fail-closed on missing or invalid X-Hub-Signature-256.
	unmergedPayload, _ := json.Marshal(map[string]any{
		"action":     "closed",
		"repository": map[string]any{"full_name": "acme/app"},
		"pull_request": map[string]any{
			"number":   77,
			"state":    "closed",
			"merged":   false,
			"html_url": "https://github.com/acme/app/pull/77",
		},
	})
	if st, body := postRawWebhook(t, env.Daemon.BaseURL()+"/v1/webhooks/github", "", "pull_request", unmergedPayload); st != http.StatusUnauthorized {
		t.Fatalf("missing signature status = %d, want 401 (body=%s)", st, body)
	}
	if st, body := postRawWebhook(t, env.Daemon.BaseURL()+"/v1/webhooks/github", "sha256=deadbeef", "pull_request", unmergedPayload); st != http.StatusUnauthorized {
		t.Fatalf("bad signature status = %d, want 401 (body=%s)", st, body)
	}

	// Unmerged closed webhook leaves item open.
	if st, body := postRawWebhook(t, env.Daemon.BaseURL()+"/v1/webhooks/github", signGitHubWebhook(ghWebhookSecret, unmergedPayload), "pull_request", unmergedPayload); st != http.StatusNoContent {
		t.Fatalf("valid unmerged webhook status = %d, want 204 (body=%s)", st, body)
	}
	var item1State struct {
		CurrentStepID string `json:"current_step_id"`
	}
	if _, _, err := c.GetJSON("/v1/items/"+item1ID, &item1State); err != nil || item1State.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("item1 CurrentStepID after unmerged webhook = %q, want stp_df_github_pr_open (err=%v)", item1State.CurrentStepID, err)
	}

	// 4. Valid signed GitHub merged webhook closes item1 -> done + closes linked issue + records system:github-webhook.
	pr77Merged.Store(true)
	mergedPayload, _ := json.Marshal(map[string]any{
		"action":     "closed",
		"repository": map[string]any{"full_name": "acme/app"},
		"pull_request": map[string]any{
			"number":   77,
			"state":    "closed",
			"merged":   true,
			"html_url": "https://github.com/acme/app/pull/77",
		},
	})
	if st, body := postRawWebhook(t, env.Daemon.BaseURL()+"/v1/webhooks/github", signGitHubWebhook(ghWebhookSecret, mergedPayload), "pull_request", mergedPayload); st != http.StatusNoContent {
		t.Fatalf("merged webhook status = %d, want 204 (body=%s)", st, body)
	}
	if _, _, err := c.GetJSON("/v1/items/"+item1ID, &item1State); err != nil || item1State.CurrentStepID != "stp_df_done" {
		t.Fatalf("item1 CurrentStepID after merged webhook = %q, want stp_df_done (err=%v)", item1State.CurrentStepID, err)
	}
	if closeIssueCalls.Load() < 1 {
		t.Fatalf("expected linked GitHub issue #10 close call, got %d", closeIssueCalls.Load())
	}

	var hist1 []struct {
		ToStepID    string `json:"to_step_id"`
		TriggeredBy string `json:"triggered_by"`
	}
	if status, _, err := c.GetJSON("/v1/items/"+item1ID+"/history", &hist1); err != nil || status != http.StatusOK {
		t.Fatalf("item1 history: status=%d err=%v", status, err)
	}
	var sawWebhookActor bool
	for _, h := range hist1 {
		if h.ToStepID == "stp_df_done" && h.TriggeredBy == "system:github-webhook" {
			sawWebhookActor = true
		}
	}
	if !sawWebhookActor {
		t.Fatalf("expected transition history triggered_by=system:github-webhook, got %+v", hist1)
	}

	// 5. Second item -> PR #78 -> outbound reconcile via compiled `flow items sync <id>`.
	item2ID := createAndPublish("Follow-up sync item", "feat/v011-sync", 11)
	pr78Closed.Store(true)
	pr78Merged.Store(true)

	xdgDir := filepath.Join(secDir, "xdg")
	_ = os.MkdirAll(xdgDir, 0o750)
	tokFile := filepath.Join(secDir, "cli.tok")
	if err := os.WriteFile(tokFile, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), secDir, xdgDir,
		[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tokFile},
		"items", "sync", item2ID, "--json",
	)
	if code != 0 {
		t.Fatalf("flow items sync exited %d: stderr=%s stdout=%s", code, errOut, out)
	}
	var item2State struct {
		CurrentStepID string `json:"current_step_id"`
	}
	if _, _, err := c.GetJSON("/v1/items/"+item2ID, &item2State); err != nil || item2State.CurrentStepID != "stp_df_done" {
		t.Fatalf("item2 CurrentStepID after items sync = %q, want stp_df_done (err=%v)", item2State.CurrentStepID, err)
	}

	var hist2 []struct {
		ToStepID    string `json:"to_step_id"`
		TriggeredBy string `json:"triggered_by"`
	}
	if status, _, err := c.GetJSON("/v1/items/"+item2ID+"/history", &hist2); err != nil || status != http.StatusOK {
		t.Fatalf("item2 history: status=%d err=%v", status, err)
	}
	var sawSyncActor bool
	for _, h := range hist2 {
		if h.ToStepID == "stp_df_done" && h.TriggeredBy == "system:github-sync" {
			sawSyncActor = true
		}
	}
	if !sawSyncActor {
		t.Fatalf("expected transition history triggered_by=system:github-sync, got %+v", hist2)
	}
}
