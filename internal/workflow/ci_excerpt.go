// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// ciExcerptTimeout bounds all Combine calls for one message, so that the
	// message is never held up for long.
	ciExcerptTimeout = 5 * time.Second
	// maxCIExcerptChecks caps the failed checks whose logs are fetched.
	maxCIExcerptChecks = 3
	// maxCIExcerptLines caps the lines shown per check.
	maxCIExcerptLines = 40
	// maxCIExcerptLineLen caps the length of one shown line.
	maxCIExcerptLineLen = 300
)

// ansiEscape matches terminal escape sequences, which CI logs are full of.
var ansiEscape = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)

// ciExcerpts returns the log excerpts of a commit's failed checks from
// Combine, ready to append to a ❌ CI message; empty when there are none or
// Combine cannot give them. It never fails: the message goes out without them.
func (s *Service) ciExcerpts(ctx context.Context, inst *domain.WorkflowInstance, gh forgeInstanceConfig, sha string) string {
	reader, ok := s.forges.CILogs("combine")
	repo := strings.TrimSpace(instanceConfig(inst, "combine").Repo)
	if !ok || repo == "" || sha == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, ciExcerptTimeout)
	defer cancel()

	checks, err := reader.ListCIChecks(ctx, repo, sha)
	if err != nil {
		logCIExcerptError(repo, sha, err)
		return ""
	}
	var failed []domain.CICheck
	for _, c := range checks {
		if c.Failed() && c.JobID != "" && !slices.Contains(gh.NonBlockingChecks, c.Name) {
			failed = append(failed, c)
		}
	}
	slices.SortStableFunc(failed, func(a, b domain.CICheck) int { return strings.Compare(a.Name, b.Name) })
	shown := failed[:min(len(failed), maxCIExcerptChecks)]

	excerpts := make([][]string, len(shown))
	errs := make([]error, len(shown))
	var wg sync.WaitGroup
	for i, c := range shown {
		wg.Go(func() { excerpts[i], errs[i] = reader.CIJobExcerpt(ctx, repo, c.JobID) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		logCIExcerptError(repo, sha, err)
	}

	var b strings.Builder
	for i, c := range shown {
		block := formatCIExcerpt(excerpts[i])
		if block == "" {
			continue
		}
		fmt.Fprintf(&b, "\n\n%s", mdCode(c.Name, 80))
		if u := safeURL(c.HTMLURL, ""); u != "" {
			fmt.Fprintf(&b, " ([log](%s))", u)
		}
		fmt.Fprintf(&b, ":\n%s", block)
	}
	if b.Len() == 0 {
		return ""
	}
	if more := len(failed) - len(shown); more > 0 {
		fmt.Fprintf(&b, "\n\nAnd %d more failed %s.", more, plural(more, "check", "checks"))
	}
	return b.String()
}

// logCIExcerptError logs once per message. A missing upstream permission is
// expected until the token can read Actions, so it is not a warning.
func logCIExcerptError(repo, sha string, err error) {
	if errors.Is(err, domain.ErrUpstreamPermission) {
		log.Info("ci log excerpts unavailable: Combine's upstream token lacks a permission; sending the CI message without them", "repo", repo, "sha", cleanSHA(sha), "err", err)
		return
	}
	log.Warn("ci log excerpts unavailable; sending the CI message without them", "repo", repo, "sha", cleanSHA(sha), "err", err)
}

// formatCIExcerpt renders the last lines of an excerpt as a fenced code block
// that its content cannot close. Empty when no line has text.
func formatCIExcerpt(lines []string) string {
	clean := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
				return -1
			}
			return r
		}, ansiEscape.ReplaceAllString(l, ""))
		clean = append(clean, truncate(strings.TrimRightFunc(l, unicode.IsSpace), maxCIExcerptLineLen))
	}
	start := slices.IndexFunc(clean, func(l string) bool { return l != "" })
	if start < 0 {
		return ""
	}
	end := len(clean)
	for clean[end-1] == "" {
		end--
	}
	clean = clean[start:end]
	var head string
	if extra := len(clean) - maxCIExcerptLines; extra > 0 {
		head = fmt.Sprintf("… %d earlier %s\n", extra, plural(extra, "line", "lines"))
		clean = clean[extra:]
	}
	body := head + strings.Join(clean, "\n")
	fence := strings.Repeat("`", max(3, longestRun(body, '`')+1))
	return fence + "text\n" + body + "\n" + fence
}

func longestRun(s string, c rune) int {
	best, cur := 0, 0
	for _, r := range s {
		if r == c {
			cur++
			best = max(best, cur)
		} else {
			cur = 0
		}
	}
	return best
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
