// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestReviewFlags_HandIn hands items in whose branch changes tests and CI
// config: the notice and the item say so, unless review_flags is empty. When
// Combine cannot compare, the hand-in still goes through, marked "not checked".
func TestReviewFlags_HandIn(t *testing.T) {
	repo := harness.NewGitRepo(t, "app")
	base := map[string]string{"main.go": "package main\n", "a_test.go": "package main\n", "old_test.go": "package main\n\n// covers the parser\n", "mise.toml": "[tools]\n"}
	repo.CommitFiles(t, "master", "master", base)
	head := repo.CommitFiles(t, "feat/w", "master", map[string]string{
		"main.go": "package main\n\nfunc main() {}\n", "a_test.go": "package main\n\nfunc TestA(t *testing.T) { t.Skip(\"later\") }\n", "mise.toml": "[tools]\ngo = \"1\"\n",
	})
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))

	create := func(name string, runtime map[string]any) (int, string) {
		t.Helper()
		var inst struct {
			ID string `json:"id"`
		}
		status, body, err := c.PostJSON("/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": name,
			"integration_configs": []map[string]any{
				{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
				{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
				{"adapter_type": "runtime", "config": runtime},
			},
		}, &inst)
		if err != nil {
			t.Fatalf("create instance: body=%s err=%v", body, err)
		}
		return status, inst.ID
	}
	type flags struct {
		Summary string `json:"summary"`
		Checked bool   `json:"checked"`
		Commit  string `json:"commit"`
		Files   []struct {
			Path        string `json:"path"`
			Status      string `json:"status"`
			Kind        string `json:"kind"`
			DeletedTest bool   `json:"deleted_test"`
			SkipLines   int    `json:"skip_lines"`
		} `json:"files"`
	}
	notices := 0
	// handIn returns the item's flags and the notice's text after the first line.
	handIn := func(instID string) (*flags, string) {
		t.Helper()
		var item struct {
			ID     string `json:"id"`
			Fields struct {
				ReviewFlags *flags `json:"review_flags"`
			} `json:"fields"`
		}
		if status, body, err := c.PostJSON("/v1/instances/"+instID+"/items", map[string]any{
			"title": "Work", "fields": map[string]any{"combine_branch": "feat/w"},
		}, &item); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
		}
		moveItem(t, c, item.ID, "trn_df_start")
		moveItem(t, c, item.ID, "trn_df_review")
		notices++
		eventually(t, "hand-in notice", func() bool { return len(env.Sharkfin.Messages()) == notices })
		if status, body, err := c.GetJSON("/v1/items/"+item.ID, &item); err != nil || status != http.StatusOK {
			t.Fatalf("get item: status=%d body=%s err=%v", status, body, err)
		}
		_, rest, _ := strings.Cut(env.Sharkfin.Messages()[notices-1].Body, "\n")
		return item.Fields.ReviewFlags, rest
	}

	if status, _ := create("bad", map[string]any{"review_flags": "tests/**"}); status != http.StatusUnprocessableEntity {
		t.Fatalf("bad review_flags: status=%d, want 422", status)
	}

	_, on := create("on", map[string]any{})
	const summary = "changes tests/CI: 3 files, 1 test file deleted, 1 added line skipping tests"
	got, line := handIn(on)
	if line != "⚠ "+summary {
		t.Errorf("notice line = %q, want %q", line, summary)
	}
	if got == nil || got.Summary != summary || !got.Checked || got.Commit != head || len(got.Files) != 3 {
		t.Fatalf("review_flags = %+v, want %q at %s", got, summary, head)
	}
	for _, f := range got.Files {
		want := map[string]string{"a_test.go": "modified test", "old_test.go": "deleted test", "mise.toml": "modified ci"}[f.Path]
		if f.Status+" "+f.Kind != want || f.DeletedTest != (f.Path == "old_test.go") || (f.SkipLines == 1) != (f.Path == "a_test.go") {
			t.Errorf("file = %+v, want %q", f, want)
		}
	}

	_, off := create("off", map[string]any{"review_flags": []string{}})
	if got, line := handIn(off); got != nil || line != "" {
		t.Errorf("off: review_flags = %+v, notice line %q, want none", got, line)
	}

	repo.CompareDown.Store(true)
	if got, line := handIn(on); got == nil || got.Checked || got.Summary != "changes to tests/CI: not checked" || line != "⚠ "+got.Summary {
		t.Errorf("Combine down: review_flags = %+v, notice line %q", got, line)
	}
}
