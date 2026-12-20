// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// checks builds a list from name, state pairs.
func checks(pairs ...string) []domain.CommitCheck {
	var out []domain.CommitCheck
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, domain.CommitCheck{Name: pairs[i], State: pairs[i+1]})
	}
	return out
}

const (
	awaitedPR   = `{"github_pr_number":7,"github_pr_state":"open","github_pr_head_sha":"` + headSHA + `","upstream_branch":"feat/x"}`
	nonBlocking = `{"repo":"org/pub","default_base":"master","events":true,"non_blocking_checks":["NVDA","VoiceOver"]}`
)

func ciEvent(result string) domain.UpstreamEvent {
	return domain.UpstreamEvent{Type: "ci", Action: "completed", Result: result, CommitSHA: headSHA, Branch: "feat/x"}
}

func runEvent(id int64, sha, result string) domain.UpstreamEvent {
	return domain.UpstreamEvent{Type: "workflow_run", Action: "completed", Title: "CI", Result: result, CommitSHA: sha, Branch: "feat/x", RunID: id}
}

func TestCINotice_FollowsCheckRuns(t *testing.T) {
	cases := []struct {
		name   string
		cfg    string
		fields string
		ev     domain.UpstreamEvent
		checks []domain.CommitCheck
		want   []string // substrings of the one notice; empty = none
		not    string
	}{
		{"cancelled and success, ci says success", eventsGitHubConfig, awaitedPR, ciEvent("success"),
			checks("visual", "cancelled", "sr", "success"), []string{"CI did not pass", "Not passed: `visual` (cancelled).", "wi_wk"}, "`sr`"},
		{"ci says cancelled", eventsGitHubConfig, awaitedPR, ciEvent("cancelled"),
			checks("visual", "cancelled"), []string{"CI did not pass"}, ""},
		{"timed out", eventsGitHubConfig, awaitedPR, ciEvent("failure"),
			checks("visual", "timed_out"), []string{"CI did not pass", "`visual` (timed out)"}, ""},
		{"action required, stale and unknown states", eventsGitHubConfig, awaitedPR, ciEvent("success"),
			checks("a", "action_required", "b", "stale", "c", "new_state"), []string{"`a` (action required), `b` (stale), `c` (new state)"}, ""},
		{"skipped and neutral pass", eventsGitHubConfig, awaitedPR, ciEvent("success"),
			checks("a", "skipped", "b", "neutral", "c", "success"), []string{"CI passed"}, "Not passed"},
		{"unfinished", eventsGitHubConfig, awaitedPR, ciEvent("success"),
			checks("a", "in_progress", "b", "failure"), nil, ""},
		{"failed but not blocking", nonBlocking, awaitedPR, ciEvent("failure"),
			checks("visual", "success", "NVDA", "in_progress", "VoiceOver", "cancelled"),
			[]string{"CI passed", "Did not pass, but does not block: `NVDA` (in progress), `VoiceOver` (cancelled)."}, "No check"},
		{"blocking and not blocking", nonBlocking, awaitedPR, ciEvent("failure"),
			checks("visual", "cancelled", "NVDA", "success", "VoiceOver", "failure"),
			[]string{"CI did not pass", "Not passed: `visual` (cancelled).", "does not block: `VoiceOver` (failure)."}, ""},
		{"renamed job blocks and is reported", nonBlocking, awaitedPR, ciEvent("failure"),
			checks("NVDA", "success", "VoiceOver 2", "failure"),
			[]string{"CI did not pass", "`VoiceOver 2` (failure)", "No check on this commit is named `VoiceOver`,"}, ""},
		{"passed without the listed checks", nonBlocking, awaitedPR, ciEvent("success"),
			checks("visual", "success"), []string{"CI passed"}, "No check"},
		{"passed with one listed check cancelled and one missing", nonBlocking, awaitedPR, ciEvent("cancelled"),
			checks("visual", "success", "NVDA", "cancelled"),
			[]string{"CI passed", "Did not pass, but does not block: `NVDA` (cancelled)."}, "No check"},
		{"names match exactly", nonBlocking, awaitedPR, ciEvent("failure"),
			checks("nvda", "failure", "VoiceOver", "success"), []string{"Not passed: `nvda`"}, ""},
		{"cancelled on the trunk, nobody waiting", eventsGitHubConfig, `{}`,
			domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "cancelled", CommitSHA: "c1", Branch: "master"},
			checks("visual", "cancelled"), []string{"CI did not pass"}, ""},
		{"cancelled on a commit that is not the head", eventsGitHubConfig, awaitedPR,
			domain.UpstreamEvent{Type: "ci", Action: "completed", Result: "cancelled", CommitSHA: "c1", Branch: "feat/x"},
			checks("visual", "cancelled"), nil, ""},
		{"failed but GitHub lists nothing", eventsGitHubConfig, awaitedPR, ciEvent("failure"), nil, []string{"CI failed"}, "passed"},
		{"cancelled but GitHub lists nothing", eventsGitHubConfig, awaitedPR, ciEvent("cancelled"), nil, []string{"could not be read"}, "CI passed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newEventsFixture(t, c.cfg, c.fields)
			f.gh.checks = c.checks
			f.feed.add(c.ev)
			f.poll(t)
			got := f.chat.all()
			if len(c.want) == 0 {
				if len(got) != 0 {
					t.Fatalf("posted %q, want nothing", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("posted %q, want one notice", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("notice = %q, want %q", got[0], w)
				}
			}
			if c.not != "" && strings.Contains(got[0], c.not) {
				t.Errorf("notice = %q, must not have %q", got[0], c.not)
			}
		})
	}
}

// Combine repeats ci only when its own result changes, so later workflow runs
// must bring the news, once per changed outcome.
func TestCINotice_OncePerChangedOutcome(t *testing.T) {
	f := newEventsFixture(t, nonBlocking, awaitedPR)
	step := func(want string, ev domain.UpstreamEvent, c []domain.CommitCheck) {
		t.Helper()
		before := len(f.chat.notices)
		f.gh.checks = c
		f.feed.add(ev)
		f.poll(t)
		got := f.chat.all()[before:]
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !strings.Contains(got[0], want)) {
			t.Fatalf("after event %d posted %q, want %q", len(f.feed.events), got, want)
		}
	}
	bad := checks("visual", "failure", "NVDA", "success", "VoiceOver", "cancelled")
	good := checks("visual", "success", "NVDA", "success", "VoiceOver", "cancelled")

	step("", runEvent(1, headSHA, "failure"), bad) // the first ci event reports it
	if f.gh.checkRead != 0 {
		t.Fatalf("read checks %d times before the first ci event", f.gh.checkRead)
	}
	step("did not pass", ciEvent("failure"), bad)
	step("", runEvent(2, headSHA, "cancelled"), bad)
	step("", runEvent(1, headSHA, "failure"), checks("visual", "in_progress"))
	step("CI passed", runEvent(1, headSHA, "success"), good) // ci stays failure
	step("", ciEvent("failure"), good)
	step("", ciEvent("success"), checks("visual", "success", "NVDA", "success", "VoiceOver", "success"))
	step("did not pass", runEvent(1, headSHA, "failure"), bad) // the same failure again is news
	step("`visual` (cancelled)", ciEvent("cancelled"), checks("visual", "cancelled"))
	step("CI passed", ciEvent("success"), good)

	keys := map[string]bool{}
	for _, n := range f.chat.notices {
		keys[n.IdempotencyKey] = true
	}
	if len(keys) != len(f.chat.notices) {
		t.Fatalf("%d notices share keys: %v", len(f.chat.notices), keys)
	}
}

func TestCINotice_QuietWhenNewerPushReplacedTheCommit(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, awaitedPR)
	f.gh.checks = checks("visual", "cancelled")
	started := runEvent(2, "c2", "")
	started.Action = "started"
	f.feed.add(started)
	f.feed.add(runEvent(1, headSHA, "cancelled"))
	f.feed.add(ciEvent("cancelled"))
	f.poll(t)
	if len(f.chat.notices) != 0 {
		t.Fatalf("posted %q", f.chat.all())
	}
	// A real failure is reported even then.
	f.gh.checks = checks("visual", "failure")
	f.feed.add(ciEvent("failure"))
	f.poll(t)
	if len(f.chat.notices) != 1 {
		t.Fatalf("posted %q", f.chat.all())
	}
}

func TestCINotice_ChecksUnreadable(t *testing.T) {
	ctx := context.Background()
	t.Run("refused", func(t *testing.T) {
		f := newEventsFixture(t, eventsGitHubConfig, awaitedPR)
		f.gh.checksErr = fmt.Errorf("%w: 403", domain.ErrPermissionDenied)
		f.feed.add(ciEvent("success"))
		f.feed.add(ciEvent("success"))
		f.feed.events[0].RecordedAt = time.Now()
		f.poll(t)
		got := f.chat.all()
		if len(got) != 1 || !strings.Contains(got[0], "could not be read") || strings.Contains(got[0], "CI passed") {
			t.Fatalf("posted %q", got)
		}
	})
	for _, cause := range []error{errors.New("github HTTP 502"), fmt.Errorf("%w: API rate limit exceeded", domain.ErrPermissionDenied)} {
		t.Run("retried after "+cause.Error(), func(t *testing.T) {
			f := newEventsFixture(t, eventsGitHubConfig, awaitedPR)
			f.gh.checksErr = cause
			f.feed.add(ciEvent("success"))
			f.feed.events[0].RecordedAt = time.Now()
			if err := f.svc.PollGitHubEvents(ctx)["ins_wk"]; err == nil || len(f.chat.notices) != 0 {
				t.Fatalf("err = %v, posted %q", err, f.chat.all())
			}
			f.gh.checksErr, f.gh.checks = nil, checks("visual", "success")
			f.poll(t)
			if got := f.chat.all(); len(got) != 1 || !strings.Contains(got[0], "CI passed") {
				t.Fatalf("posted %q", got)
			}
		})
	}
	t.Run("given up on an old event", func(t *testing.T) {
		f := newEventsFixture(t, eventsGitHubConfig, awaitedPR)
		f.gh.checksErr = errors.New("github HTTP 502")
		f.feed.add(ciEvent("success"))
		f.feed.events[0].RecordedAt = time.Now().Add(-time.Hour)
		f.poll(t)
		if got := f.chat.all(); len(got) != 1 || !strings.Contains(got[0], "could not be read") {
			t.Fatalf("posted %q", got)
		}
	})
}

// A release run that fails after CI passed is posted once, whichever of its
// events reports it.
func TestCINotice_FailedReleaseAfterCIPassed(t *testing.T) {
	f := newEventsFixture(t, eventsGitHubConfig, `{}`)
	on := func(e domain.UpstreamEvent) domain.UpstreamEvent { e.CommitSHA, e.Branch = "c1", "master"; return e }
	f.gh.checks = checks("build", "success")
	f.feed.add(on(ciEvent("success")))
	f.poll(t)
	f.gh.checks = checks("build", "success", "publish", "failure")
	run := on(runEvent(9, "c1", "failure"))
	run.Title = "Release"
	f.feed.add(run)
	ci := on(ciEvent("failure"))
	ci.Title = "Release"
	f.feed.add(ci)
	f.feed.add(domain.UpstreamEvent{Type: "release", Action: "failed", Title: "Release", CommitSHA: "c1", RunID: 9})
	f.poll(t)
	if got := f.chat.all(); len(got) != 1 || !strings.Contains(got[0], "`publish` (failure)") {
		t.Fatalf("posted %q", got)
	}
}

func (f *commitFixture) mergeOverriding(reason string) error {
	_, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge",
		ActorAgentID: "named", CallerIDs: []string{"lead"}, Reason: "a normal comment", OverrideChecks: &reason})
	return err
}

func (f *commitFixture) setNonBlocking(t *testing.T, names string) {
	t.Helper()
	inst, err := f.store.GetInstance(context.Background(), "ins_pr")
	if err != nil {
		t.Fatal(err)
	}
	inst.IntegrationConfigs[0].Config = json.RawMessage(`{"repo":"org/app","non_blocking_checks":` + names + `}`)
	if err := f.store.UpdateInstance(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
}

func TestMergeChecks(t *testing.T) {
	for _, state := range []string{"queued", "in_progress", "pending", "failure", "error", "cancelled", "timed_out", "action_required", "stale", "startup_failure", ""} {
		t.Run("blocked by "+state, func(t *testing.T) {
			f := newCommitFixture(t)
			f.forge.checks = checks("ci", "success", "visual", state)
			err := f.merge()
			f.assertRefused(t, err, "Not passed:\n  visual: ", sha1Approved, "--override-checks")
			if !errors.Is(err, domain.ErrChecksNotPassed) || strings.Contains(err.Error(), "ci: ") {
				t.Errorf("err = %v", err)
			}
			if f.forge.checkedSHA != sha1Approved {
				t.Errorf("checked %s", f.forge.checkedSHA)
			}
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		f := newCommitFixture(t)
		f.forge.checksErr = errors.New("github down")
		err := f.merge()
		f.assertRefused(t, err, "could not be verified", "github down")
		if errors.Is(err, domain.ErrChecksNotPassed) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("listed name without a check", func(t *testing.T) {
		f := newCommitFixture(t)
		f.setNonBlocking(t, `["NVDA"]`)
		f.forge.checks = checks("NVDA 2", "failure")
		f.assertRefused(t, f.merge(), "NVDA 2: failure", "renamed?):\n  NVDA\n")
	})
	for name, list := range map[string][]domain.CommitCheck{
		"no checks":           nil,
		"skipped and neutral": checks("a", "skipped", "b", "neutral", "c", "success"),
		"not blocking":        checks("a", "success", "NVDA", "in_progress", "NVDA", "cancelled"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newCommitFixture(t)
			f.setNonBlocking(t, `["NVDA"]`)
			f.forge.checks = list
			if err := f.merge(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// GitHub creates the checks of a pushed commit only after some seconds.
func TestMergeWithoutChecks(t *testing.T) {
	record := func(t *testing.T, f *commitFixture, typ, repo string) {
		t.Helper()
		if err := f.store.RecordAuditEvent(context.Background(), &domain.AuditEvent{
			Type: domain.AuditEventGitHubEventHandled, WorkflowID: "ins_pr",
			Payload: mustMarshalJSON(githubEventRecord{Type: typ, UpstreamRepo: repo}),
		}); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name    string
		setup   func(*testing.T, *commitFixture)
		want    []string // substrings of the refusal; empty = merges
		missing bool     // the refusal is ErrChecksNotPassed
	}{
		{"repository without CI", func(*testing.T, *commitFixture) {}, nil, false},
		{"base has checks", func(_ *testing.T, f *commitFixture) { f.forge.baseChecks = checks("ci", "failure") },
			[]string{"no checks yet", sha1Approved, "path filters", "--override-checks"}, true},
		{"run recorded", func(t *testing.T, f *commitFixture) { record(t, f, "workflow_run", "Org/App") },
			[]string{"no checks yet", "--override-checks"}, true},
		{"run of another repository recorded", func(t *testing.T, f *commitFixture) { record(t, f, "ci", "org/other") }, nil, false},
		{"other event recorded", func(t *testing.T, f *commitFixture) { record(t, f, "issue", "org/app") }, nil, false},
		{"base unreadable", func(_ *testing.T, f *commitFixture) { f.forge.baseChecksErr = errors.New("github down") },
			[]string{"could not be read", "base branch", baseSHA, "github down", "--override-checks"}, false},
		{"base unknown", func(_ *testing.T, f *commitFixture) { f.forge.pr.BaseSHA = "" },
			[]string{"did not report the base commit"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newCommitFixture(t)
			c.setup(t, f)
			err := f.merge()
			if len(c.want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			f.assertRefused(t, err, c.want...)
			if errors.Is(err, domain.ErrChecksNotPassed) != c.missing {
				t.Errorf("err = %v", err)
			}
			if err := f.mergeOverriding("docs only"); err != nil {
				t.Fatal(err)
			}
			a := prAudits(t, f.store, domain.AuditEventForgeChecksOverridden)
			if len(a) != 1 || a[0]["reason"] != "docs only" || (a[0]["checks_missing"] == true) != c.missing || (a[0]["checks_error"] != nil) == c.missing {
				t.Fatalf("audits = %v", a)
			}
		})
	}
	t.Run("checks present", func(t *testing.T) {
		f := newCommitFixture(t)
		f.forge.checks, f.forge.baseChecksErr = checks("ci", "success"), errors.New("must not be read")
		if err := f.merge(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMergeOverrideChecks(t *testing.T) {
	ctx := context.Background()
	failing := checks("ci", "success", "visual", "cancelled")

	t.Run("needs its own reason", func(t *testing.T) {
		f := newCommitFixture(t)
		f.forge.checks = failing
		if err := f.mergeOverriding(" "); !errors.Is(err, domain.ErrValidation) || len(f.forge.merged) != 0 {
			t.Fatalf("err = %v, merged = %v", err, f.forge.merged)
		}
		_, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge", Reason: "visual is broken"})
		f.assertRefused(t, err, "visual: cancelled")
	})
	t.Run("needs the merge permission", func(t *testing.T) {
		f := newCommitFixture(t)
		f.forge.checks = failing
		reason := "broken"
		_, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge", OverrideChecks: &reason,
			Authorize: func(_ context.Context, c string) error { return fmt.Errorf("%w: %s", domain.ErrPermissionDenied, c) }})
		if !errors.Is(err, domain.ErrPermissionDenied) || !strings.Contains(err.Error(), MergeCapability) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("only on a merge", func(t *testing.T) {
		f := newCommitFixture(t)
		reason := "broken"
		_, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge_close", OverrideChecks: &reason})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("merges and is audited", func(t *testing.T) {
		f := newCommitFixture(t)
		f.forge.checks = failing
		if err := f.mergeOverriding("visual is broken, see #1"); err != nil {
			t.Fatal(err)
		}
		a := prAudits(t, f.store, domain.AuditEventForgeChecksOverridden)
		if len(a) != 1 || a[0]["reason"] != "visual is broken, see #1" || a[0]["commit"] != sha1Approved ||
			a[0]["actor_agent_id"] != "lead" || a[0]["on_behalf_of"] != "named" || fmt.Sprint(a[0]["checks"]) != "[map[name:visual state:cancelled]]" {
			t.Fatalf("audits = %v", a)
		}
		evs, err := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_pr", EventType: string(domain.AuditEventForgeChecksOverridden)})
		if err != nil || len(evs) != 1 || evs[0].AgentID != "lead" {
			t.Fatalf("events = %+v, %v", evs, err)
		}
	})
	t.Run("merges when unreadable", func(t *testing.T) {
		f := newCommitFixture(t)
		f.forge.checksErr = errors.New("github down")
		if err := f.mergeOverriding("checked by hand"); err != nil {
			t.Fatal(err)
		}
		if a := prAudits(t, f.store, domain.AuditEventForgeChecksOverridden); len(a) != 1 || a[0]["checks_error"] != "github down" {
			t.Fatalf("audits = %v", a)
		}
	})
	t.Run("not audited when nothing was overridden", func(t *testing.T) {
		f := newCommitFixture(t)
		if err := f.mergeOverriding("just in case"); err != nil {
			t.Fatal(err)
		}
		if a := prAudits(t, f.store, domain.AuditEventForgeChecksOverridden); len(a) != 0 {
			t.Fatalf("audits = %v", a)
		}
	})
	t.Run("never skips the approved commit or GitHub", func(t *testing.T) {
		f := newCommitFixture(t)
		f.forge.checks = failing
		f.forge.pr.HeadSHA = sha2Pushed
		err := f.mergeOverriding("broken")
		f.assertRefused(t, err)
		if !errors.Is(err, domain.ErrCommitNotApproved) {
			t.Fatalf("err = %v", err)
		}
		f.forge.pr.HeadSHA = sha1Approved
		f.forge.mergeErr = fmt.Errorf("%w: branch protection", domain.ErrInvalidState)
		if err := f.mergeOverriding("broken"); !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("err = %v", err)
		}
		if a := prAudits(t, f.store, domain.AuditEventForgeChecksOverridden); len(a) != 0 {
			t.Fatalf("audited a merge that did not happen: %v", a)
		}
	})
}
