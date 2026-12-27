// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// fakeCILogs is a Combine feed that also serves CI checks and job logs.
type fakeCILogs struct {
	*fakeFeed
	checks    []domain.CICheck
	checksErr error
	excerpts  map[string][]string
	jobErr    error
	block     bool // the job log calls wait until their context ends

	mu   sync.Mutex
	repo string
	sha  string
	jobs []string
}

func (c *fakeCILogs) ListCIChecks(_ context.Context, repo, sha string) ([]domain.CICheck, error) {
	c.mu.Lock()
	c.repo, c.sha = repo, sha
	c.mu.Unlock()
	return c.checks, c.checksErr
}

func (c *fakeCILogs) CIJobExcerpt(ctx context.Context, _ string, jobID string) ([]string, error) {
	c.mu.Lock()
	c.jobs = append(c.jobs, jobID)
	c.mu.Unlock()
	if c.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.excerpts[jobID], c.jobErr
}

func newCILogsFixture(t *testing.T, logs *fakeCILogs) *eventsFixture {
	t.Helper()
	f := newEventsFixture(t, eventsGitHubConfig, awaitedPR)
	logs.fakeFeed = f.feed
	reg := domain.NewForgeRegistry()
	reg.Register(logs)
	reg.Register(f.gh)
	f.svc.WithForges(reg)
	f.gh.checks = checks("build", "failure", "lint", "failure")
	return f
}

func failedCheck(name, job string) domain.CICheck {
	return domain.CICheck{Name: name, State: "failure", JobID: job, HTMLURL: "https://github.com/org/pub/actions/runs/1/job/" + job}
}

func postCIFailure(t *testing.T, f *eventsFixture) string {
	t.Helper()
	f.feed.add(ciEvent("failure"))
	f.poll(t)
	got := f.chat.all()
	if len(got) != 1 || !strings.Contains(got[0], "❌ CI did not pass") || !strings.Contains(got[0], "wi_wk") {
		t.Fatalf("posted %q, want one ❌ notice", got)
	}
	return got[0]
}

func TestCIExcerpt_AddedToFailureNotice(t *testing.T) {
	logs := &fakeCILogs{
		checks: []domain.CICheck{
			failedCheck("lint", "2"),
			{Name: "passing", State: "success", JobID: "9"},
			failedCheck("build", "1"),
			{Name: "status context", State: "failure"}, // no job, no log
		},
		excerpts: map[string][]string{
			"1": {"", "\x1b[31mError:\x1b[0m main.go:3: undefined: x", "FAIL", ""},
			"2": {"lint says ```no```"},
		},
	}
	f := newCILogsFixture(t, logs)
	got := postCIFailure(t, f)

	if logs.repo != "pub" || logs.sha != headSHA {
		t.Fatalf("checks read for %q@%q, want the instance's Combine repo and the commit", logs.repo, logs.sha)
	}
	want := "`build` ([log](https://github.com/org/pub/actions/runs/1/job/1)):\n```text\nError: main.go:3: undefined: x\nFAIL\n```"
	if !strings.Contains(got, want) {
		t.Fatalf("notice = %q, want %q", got, want)
	}
	// Backticks in the log cannot close the fence.
	if !strings.Contains(got, "`lint`") || !strings.Contains(got, "````text\nlint says ```no```\n````") {
		t.Fatalf("notice = %q, want lint's excerpt in a longer fence", got)
	}
	if strings.Index(got, "`build`") > strings.Index(got, "`lint` (") || strings.Contains(got, "more failed") {
		t.Fatalf("notice = %q, want build before lint and nothing more", got)
	}
	if strings.Contains(got, "\x1b") || strings.Contains(got, "\n\n`status context`") {
		t.Fatalf("notice = %q", got)
	}
}

func TestCIExcerpt_CapsChecksAndLines(t *testing.T) {
	var long []string
	for i := range 50 {
		long = append(long, fmt.Sprintf("line %d", i))
	}
	logs := &fakeCILogs{excerpts: map[string][]string{}}
	for i := range 5 {
		id := fmt.Sprint(i)
		logs.checks = append(logs.checks, failedCheck("job"+id, id))
		logs.excerpts[id] = long
	}
	f := newCILogsFixture(t, logs)
	got := postCIFailure(t, f)
	if len(logs.jobs) != 3 {
		t.Fatalf("fetched logs of %v, want 3", logs.jobs)
	}
	if strings.Count(got, "```text\n") != 3 || !strings.Contains(got, "And 2 more failed checks.") {
		t.Fatalf("notice = %q, want 3 excerpts and 2 more", got)
	}
	if !strings.Contains(got, "```text\n… 10 earlier lines\nline 10\n") || strings.Contains(got, "line 9\n") || !strings.Contains(got, "line 49\n```") {
		t.Fatalf("notice = %q, want the last 40 lines", got)
	}
}

// Any failure to read the excerpts sends the notice as it was.
func TestCIExcerpt_SentWithoutExcerptsOnError(t *testing.T) {
	permission := fmt.Errorf("%w: combine GET ...: {\"error\":\"actions\"}", domain.ErrUpstreamPermission)
	cases := []struct {
		name string
		logs *fakeCILogs
	}{
		{"checks 424", &fakeCILogs{checksErr: permission}},
		{"checks fail", &fakeCILogs{checksErr: fmt.Errorf("combine HTTP 502: bad gateway")}},
		{"log 424", &fakeCILogs{checks: []domain.CICheck{failedCheck("build", "1")}, jobErr: permission}},
		{"no job id", &fakeCILogs{checks: []domain.CICheck{{Name: "build", State: "failure"}}}},
		{"empty excerpt", &fakeCILogs{checks: []domain.CICheck{failedCheck("build", "1")}, excerpts: map[string][]string{"1": {"", "\x1b[0m", "  "}}}},
		{"no failed check", &fakeCILogs{checks: []domain.CICheck{{Name: "build", State: "success", JobID: "1"}}}},
		{"timeout", &fakeCILogs{checks: []domain.CICheck{failedCheck("build", "1")}, block: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newCILogsFixture(t, c.logs)
			start := time.Now()
			got := postCIFailure(t, f)
			if strings.Contains(got, "```") || strings.Contains(got, "\n") {
				t.Fatalf("notice = %q, want it without excerpts", got)
			}
			if d := time.Since(start); d > ciExcerptTimeout+5*time.Second {
				t.Fatalf("took %v", d)
			}
		})
	}
}

// Checks the project lists as not blocking are not shown.
func TestCIExcerpt_SkipsNonBlockingChecks(t *testing.T) {
	logs := &fakeCILogs{
		checks:   []domain.CICheck{failedCheck("NVDA", "1"), failedCheck("visual", "2")},
		excerpts: map[string][]string{"1": {"nvda log"}, "2": {"visual log"}},
	}
	f := newEventsFixture(t, nonBlocking, awaitedPR)
	logs.fakeFeed = f.feed
	reg := domain.NewForgeRegistry()
	reg.Register(logs)
	reg.Register(f.gh)
	f.svc.WithForges(reg)
	f.gh.checks = checks("NVDA", "failure", "visual", "failure")
	got := postCIFailure(t, f)
	if !strings.Contains(got, "visual log") || strings.Contains(got, "nvda log") {
		t.Fatalf("notice = %q", got)
	}
}

func TestFormatCIExcerpt(t *testing.T) {
	cases := map[string]struct {
		in   []string
		want string
	}{
		"empty":        {nil, ""},
		"blank":        {[]string{" ", "\t"}, ""},
		"controls":     {[]string{"a\x00b​c\td"}, "```text\nabc d\n```"},
		"osc sequence": {[]string{"\x1b]0;title\x07ok"}, "```text\nok\n```"},
		"long line":    {[]string{strings.Repeat("x", 400)}, "```text\n" + strings.Repeat("x", 300) + "…\n```"},
		"inner blank":  {[]string{"a", "", "b"}, "```text\na\n\nb\n```"},
	}
	for name, c := range cases {
		if got := formatCIExcerpt(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
