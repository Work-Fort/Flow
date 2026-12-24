// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestReviewKind_Defaults(t *testing.T) {
	patterns, err := parseReviewFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"a_test.go": "test", "internal/x/a_test.go": "test", "web/src/a.test.ts": "test", "web/a.spec.tsx": "test",
		"test/run.sh": "test", "tests/e2e/harness/env.go": "test", "testdata/a": "test", "x/y/testdata/z/a.json": "test",
		".github/workflows/ci.yaml": "ci", ".gitlab-ci.yml": "ci", "mise.toml": "ci", ".mise/tasks/lint/go": "ci",
		"Makefile": "ci", "sub/Makefile": "ci", ".golangci.yml": "ci",
		"main.go": "", "contest/a.go": "", "latest.go": "", "web/tests.ts": "", ".github/CODEOWNERS": "", "docs/mise.toml.md": "", "tests": "",
	} {
		if got := reviewKind(patterns, name); got != want {
			t.Errorf("%s: kind %q, want %q", name, got, want)
		}
	}
}

func TestReviewKind_Configured(t *testing.T) {
	patterns, err := parseReviewFlags(json.RawMessage(`["ops/**/deploy.*","*_test.go","Makefile"]`))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"ops/deploy.sh": "other", "ops/a/b/deploy.sh": "other", "x/ops/deploy.sh": "", "ops/deploy.d/x": "",
		"a/b_test.go": "test", "Makefile": "ci", "mise.toml": "", // the list replaces the defaults
	} {
		if got := reviewKind(patterns, name); got != want {
			t.Errorf("%s: kind %q, want %q", name, got, want)
		}
	}
}

func TestMatchReviewFlags(t *testing.T) {
	defaults, _ := parseReviewFlags(nil)
	for _, tc := range []struct {
		name    string
		files   []domain.ChangedFile
		total   int // 0: all listed
		summary string
		want    []reviewFlagFile
	}{
		{name: "nothing", files: []domain.ChangedFile{{Path: "main.go", Status: "modified", AddedLines: []string{"os.exit(1)", "it.skip(2)"}}}},
		{name: "changed and deleted", files: []domain.ChangedFile{
			{Path: "a_test.go", Status: "modified"}, {Path: "b_test.go", Status: "deleted"},
			{Path: "Makefile", Status: "deleted"}, {Path: "main.go", Status: "deleted"},
		}, summary: "changes tests/CI: 3 files, 1 test file deleted", want: []reviewFlagFile{
			{Path: "a_test.go", Status: "modified", Kind: "test"}, {Path: "b_test.go", Status: "deleted", Kind: "test", DeletedTest: true},
			{Path: "Makefile", Status: "deleted", Kind: "ci"},
		}},
		{name: "renames", files: []domain.ChangedFile{
			{Path: "a.txt", OldPath: "a_test.go", Status: "renamed"}, {Path: "c_test.go", OldPath: "b_test.go", Status: "renamed"},
			{Path: "d_test.go", OldPath: "d.go", Status: "renamed"},
		}, summary: "changes tests/CI: 3 files, 1 test file deleted", want: []reviewFlagFile{
			{Path: "a.txt", OldPath: "a_test.go", Status: "renamed", Kind: "test", DeletedTest: true},
			{Path: "c_test.go", OldPath: "b_test.go", Status: "renamed", Kind: "test"},
			{Path: "d_test.go", OldPath: "d.go", Status: "renamed", Kind: "test"},
		}},
		{name: "skips", files: []domain.ChangedFile{
			{Path: "a_test.go", Status: "modified", AddedLines: []string{`	t.Skip("later")`, "	t.SkipNow()", "x := 1"}},
			{Path: "a.test.ts", Status: "added", AddedLines: []string{"it.skip('x', f)", "xit('y', f)", "exit(1)"}},
			{Path: "src/lib.rs", Status: "modified", AddedLines: []string{`    #[ignore = "slow"]`, "v.iter().skip(1)"}},
			{Path: "test_a.py", Status: "added", AddedLines: []string{"@pytest.mark.skip(reason='x')"}},
		}, summary: "changes tests/CI: 4 files, 6 added lines skipping tests", want: []reviewFlagFile{
			{Path: "a_test.go", Status: "modified", Kind: "test", SkipLines: 2}, {Path: "a.test.ts", Status: "added", Kind: "test", SkipLines: 2},
			{Path: "src/lib.rs", Status: "modified", SkipLines: 1}, {Path: "test_a.py", Status: "added", SkipLines: 1},
		}},
		{name: "large diff", files: []domain.ChangedFile{{Path: "a_test.go", Status: "modified", LinesMissing: true}, {Path: "b.go", Status: "deleted", LinesMissing: true}},
			total: 5, summary: "changes tests/CI: 1 file, 3 more changed files not checked, 1 large file checked by path only",
			want: []reviewFlagFile{{Path: "a_test.go", Status: "modified", Kind: "test"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := matchReviewFlags(defaults, &domain.BranchChanges{Commit: "c1", Files: tc.files, TotalFiles: max(tc.total, len(tc.files))})
			if tc.summary == "" {
				if got != nil {
					t.Fatalf("flags = %+v, want none", got)
				}
				return
			}
			if got == nil || !got.Checked || got.Commit != "c1" || got.Summary != tc.summary || !reflect.DeepEqual(got.Files, tc.want) {
				t.Errorf("flags = %+v, want %q, %+v", got, tc.summary, tc.want)
			}
		})
	}

	many := &domain.BranchChanges{}
	for i := range maxReviewFlagFiles + 5 {
		many.Files = append(many.Files, domain.ChangedFile{Path: fmt.Sprintf("tests/%d", i), Status: "added"})
	}
	if got := matchReviewFlags(defaults, many); len(got.Files) != maxReviewFlagFiles || got.FilesOmitted != 5 || got.Summary != "changes tests/CI: 105 files" {
		t.Errorf("many files: %d listed, %d omitted, %q", len(got.Files), got.FilesOmitted, got.Summary)
	}
}

func (f *workerFixture) reviewFlags(t *testing.T) *reviewFlags {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		ReviewFlags *reviewFlags `json:"review_flags"`
	}
	if err := json.Unmarshal(w.Fields, &fields); err != nil {
		t.Fatal(err)
	}
	return fields.ReviewFlags
}

func TestHandIn_ReviewFlags(t *testing.T) {
	const stale = `{"combine_branch":"feat/x","base_branch":"trunk","review_flags":{"summary":"old"}}`
	changes := domain.BranchChanges{Commit: "c1", TotalFiles: 1, Files: []domain.ChangedFile{{Path: "a_test.go", Status: "deleted"}}}
	for _, tc := range []struct {
		name, runtime, fields string
		changes               domain.BranchChanges
		err                   error
		req                   TransitionRequest
		summary               string // "": no flag
		asked                 bool
	}{
		{name: "flagged", runtime: `{}`, fields: stale, changes: changes, summary: "changes tests/CI: 1 file, 1 test file deleted", asked: true},
		{name: "no runtime config", fields: stale, changes: changes, summary: "changes tests/CI: 1 file, 1 test file deleted", asked: true},
		{name: "nothing to flag", runtime: `{}`, fields: stale, asked: true},
		{name: "off", runtime: `{"review_flags":[]}`, fields: stale, changes: changes},
		{name: "own patterns", runtime: `{"review_flags":["ci/**"]}`, fields: stale, changes: changes, asked: true},
		{name: "bad setting uses the defaults", runtime: `{"review_flags":"x"}`, fields: stale, changes: changes, summary: "changes tests/CI: 1 file, 1 test file deleted", asked: true},
		{name: "Combine down", runtime: `{}`, fields: stale, err: errors.New("dial combine.internal: refused"), summary: "changes to tests/CI: not checked", asked: true},
		{name: "work check skipped", runtime: `{"worker_identity":"flow-dev"}`, fields: stale, changes: changes, summary: "changes tests/CI: 1 file, 1 test file deleted", asked: true,
			req: TransitionRequest{OverrideWorkCheck: true, Reason: "text only", CallerIDs: []string{"flow-lead"}}},
		{name: "work check skipped, no branch", runtime: `{"worker_identity":"flow-dev"}`, fields: `{"review_flags":{"summary":"old"}}`, changes: changes,
			req: TransitionRequest{OverrideWorkCheck: true, Reason: "parked", CallerIDs: []string{"flow-lead"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, chat := newHandInFixture(t, tc.runtime, tc.fields)
			f.combine.changes, f.combine.changesErr = tc.changes, tc.err
			tc.req.Report = "Done."
			f.mustHandIn(t, tc.req)

			got := f.reviewFlags(t)
			if tc.summary == "" && got != nil || tc.summary != "" && (got == nil || got.Summary != tc.summary || got.Checked != (tc.err == nil)) {
				t.Errorf("field = %+v, want summary %q", got, tc.summary)
			}
			if tc.asked != (len(f.combine.changeCalls) == 1) || tc.asked && !strings.HasSuffix(f.combine.changeCalls[0], ":trunk...feat/x") {
				t.Errorf("calls = %q, want asked = %v", f.combine.changeCalls, tc.asked)
			}
			text := chat.notices[0].Content
			if tc.summary != "" && !strings.Contains(text, " Branch: feat/x.\n⚠ "+tc.summary+"\n\nDone.") || tc.summary == "" && strings.Contains(text, "⚠") {
				t.Errorf("notice = %q, want summary %q", text, tc.summary)
			}
		})
	}
}

// A refused hand-in is not checked.
func TestHandIn_ReviewFlagsAfterWorkCheck(t *testing.T) {
	f, _ := newHandInFixture(t, `{}`, `{"combine_branch":"feat/x"}`)
	f.combine.res.HasNewCommits = false
	if err := f.handIn(TransitionRequest{}); !errors.Is(err, domain.ErrHandInRefused) {
		t.Fatalf("err = %v, want ErrHandInRefused", err)
	}
	if len(f.combine.changeCalls) != 0 || f.reviewFlags(t) != nil {
		t.Errorf("calls = %q, flags = %+v, want none", f.combine.changeCalls, f.reviewFlags(t))
	}
}
