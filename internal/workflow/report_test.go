// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCleanReport_SizeLimit(t *testing.T) {
	if _, err := CleanReport(strings.Repeat("a", MaxReportBytes)); err != nil {
		t.Errorf("report of exactly %d bytes: %v", MaxReportBytes, err)
	}
	if _, err := CleanReport(strings.Repeat("a", MaxReportBytes+1)); !errors.Is(err, ErrReportTooLarge) {
		t.Errorf("report one byte over: err = %v, want ErrReportTooLarge", err)
	}
	// The limit is in bytes, not characters.
	if _, err := CleanReport(strings.Repeat("é", MaxReportBytes/2+1)); !errors.Is(err, ErrReportTooLarge) {
		t.Errorf("multi-byte report over the limit: err = %v, want ErrReportTooLarge", err)
	}
	if got, err := CleanReport(" \n\t"); err != nil || got != "" {
		t.Errorf("blank report = %q, %v; want empty", got, err)
	}
}

func TestCleanReport_Redacts(t *testing.T) {
	secrets := []string{
		"sfk_abcdefghij", "flk_abcdefghij", "ghp_abcdefghij", "github_pat_abcdefghij",
		"sk-ant-abcdefghij", "sk-abcdefghijkl", "AKIAABCDEFGHIJKLMNOP",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----",
		"eyJhbGciOiJ.eyJzdWIiOiJ.c2lnbmF0dXJl",
		"Bearer abcdefghijklmnop",
	}
	for _, s := range secrets {
		got, err := CleanReport("## Done\n\nused " + s + " here")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, s) || !strings.Contains(got, "[REDACTED:") || !strings.HasPrefix(got, "## Done\n\nused ") {
			t.Errorf("CleanReport(%q) = %q", s, got)
		}
	}
	plain := "## Report\n\n- tests pass\n- branch feat/x"
	if got, _ := CleanReport(plain); got != plain {
		t.Errorf("plain report changed: %q", got)
	}
}

func TestReportExcerpt_Cut(t *testing.T) {
	short := "## Report\n\nAll good."
	if got := reportExcerpt(short, "wi_x"); got != short {
		t.Errorf("short report = %q", got)
	}
	long := strings.Repeat("ü", handInReportChars+500)
	got := reportExcerpt(long, "wi_x")
	if !strings.HasSuffix(got, "(full report on the item: wi_x)") {
		t.Errorf("cut report does not point to the item: %q", got[len(got)-60:])
	}
	if n := len([]rune(got)); n > handInReportChars+60 || n < handInReportChars {
		t.Errorf("cut report has %d characters, want about %d", n, handInReportChars)
	}
	// It prefers to cut at a line end near the limit.
	lines := strings.Repeat(strings.Repeat("x", 99)+"\n", 40)
	got = reportExcerpt(lines, "wi_x")
	body := strings.SplitN(got, "\n\n… (full report", 2)[0]
	if !strings.HasSuffix(body, strings.Repeat("x", 99)) || len(body) > handInReportChars {
		t.Errorf("cut not at a line end: …%q", body[len(body)-20:])
	}
}

func TestHandInNotice_Report(t *testing.T) {
	const ready = "📥 wi_wk (X) is ready for review. Branch: feat/x."
	f, chat := newHandInFixture(t, `{}`, `{"combine_branch":"feat/x"}`)
	f.mustHandIn(t, TransitionRequest{Report: "## Report\n\nDone with sfk_abcdefghij.\n"})
	if len(chat.notices) != 1 {
		t.Fatalf("notices = %+v", chat.notices)
	}
	want := ready + "\n\n## Report\n\nDone with [REDACTED:sharkfin_key]."
	if got := chat.notices[0].Content; got != want {
		t.Errorf("notice = %q, want %q", got, want)
	}
	hist, err := f.store.GetTransitionHistory(context.Background(), "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	last := hist[len(hist)-1]
	if last.TransitionID != "trn_df_review" || last.Report != "## Report\n\nDone with [REDACTED:sharkfin_key].\n" {
		t.Errorf("history entry = %+v", last)
	}

	// Too large: refused before anything moves.
	f, chat = newHandInFixture(t, `{}`, `{"combine_branch":"feat/x"}`)
	if err := f.handIn(TransitionRequest{Report: strings.Repeat("a", MaxReportBytes+1)}); !errors.Is(err, ErrReportTooLarge) {
		t.Fatalf("over-size report: err = %v", err)
	}
	f.svc.handIns.wg.Wait()
	if len(chat.notices) != 0 {
		t.Errorf("refused hand-in posted %+v", chat.notices)
	}

	// Without a report the notice is as before.
	f, chat = newHandInFixture(t, `{}`, `{"combine_branch":"feat/x"}`)
	f.mustHandIn(t, TransitionRequest{})
	if got := chat.notices[0].Content; got != ready {
		t.Errorf("notice without report = %q", got)
	}
}
