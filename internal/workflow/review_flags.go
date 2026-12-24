// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// reviewFlagsField is the item field that says what a reviewer should look at
// in the hand-in. The hand-in sets or removes it.
const reviewFlagsField = "review_flags"

// reviewFlagsTimeout bounds asking Combine for the changes, so that a slow
// Combine does not hold up the hand-in.
const reviewFlagsTimeout = 10 * time.Second

// maxReviewFlagFiles is how many files the item field lists.
const maxReviewFlagFiles = 100

// Kinds of flagged files.
const (
	reviewKindTest  = "test"
	reviewKindCI    = "ci"
	reviewKindOther = "other" // matches only a pattern of the instance's own
)

var (
	defaultTestPatterns = []string{"*_test.*", "*.test.*", "*.spec.*", "test/**", "tests/**", "**/testdata/**"}
	defaultCIPatterns   = []string{".github/workflows/**", ".gitlab-ci.yml", "mise.toml", ".mise/**", "Makefile", ".golangci.*"}
)

var (
	// skipLine matches lines that skip a test, in any file.
	skipLine = regexp.MustCompile(`\bt\.Skip(Now|f)?\(|\bxit\(|@pytest\.mark\.skip|#\[ignore\b`)
	// skipCall is ordinary code (an iterator, say) outside test files.
	skipCall = regexp.MustCompile(`\.skip\(`)
)

// reviewFlags is the value of the review_flags field.
type reviewFlags struct {
	Summary string `json:"summary"`
	Checked bool   `json:"checked"`
	Commit  string `json:"commit,omitempty"`
	// Files lists the flagged files, FilesOmitted counts those over
	// maxReviewFlagFiles.
	Files        []reviewFlagFile `json:"files,omitempty"`
	FilesOmitted int              `json:"files_omitted,omitempty"`
	// Unlisted counts changed files that Combine left out of a large diff,
	// LinesUnchecked files whose lines it left out: only their paths were
	// checked.
	Unlisted       int `json:"unlisted,omitempty"`
	LinesUnchecked int `json:"lines_unchecked,omitempty"`
}

type reviewFlagFile struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"`
	Status  string `json:"status"`
	// Kind is empty for a file that is only listed for its SkipLines.
	Kind string `json:"kind,omitempty"`
	// DeletedTest: a test file was deleted, or renamed to something that is
	// not one.
	DeletedTest bool `json:"deleted_test,omitempty"`
	// SkipLines counts added lines that skip a test.
	SkipLines int `json:"skip_lines,omitempty"`
}

// flagReviewChanges records on item which tests and CI config its branch
// changes, for the reviewer. It only informs: when Combine cannot tell, the
// flag says so, and the hand-in goes on.
func (s *Service) flagReviewChanges(ctx context.Context, inst *domain.WorkflowInstance, hook hookConfig, item *domain.WorkItem) {
	fields := decodeFieldsMap(item.Fields)
	delete(fields, reviewFlagsField) // an earlier hand-in's
	rcfg, _ := runtimeConfig(inst)
	patterns, err := parseReviewFlags(rcfg.ReviewFlags)
	if err != nil {
		log.Warn("bad review_flags in the runtime config; using the default patterns", "instance", inst.ID, "err", err)
	}
	repo, branch := handInRepo(inst, hook, item), trimBranch(stringField(item.Fields, "combine_branch"))
	// Without a branch (a hand-in that skipped the work check) there is
	// nothing to look at.
	if len(patterns) > 0 && repo != "" && branch != "" {
		changes, err := s.branchChanges(ctx, repo, handInBase(inst, hook, item), branch)
		if err != nil {
			log.Warn("could not check a hand-in for changes to tests and CI config", "work_item", item.ID, "err", err)
			fields[reviewFlagsField] = reviewFlags{Summary: "changes to tests/CI: not checked"}
		} else if flags := matchReviewFlags(patterns, changes); flags != nil {
			fields[reviewFlagsField] = flags
		}
	}
	if err := s.saveItemFields(ctx, item, fields); err != nil {
		log.Warn("could not save the review flags of a hand-in", "work_item", item.ID, "err", err)
	}
}

func (s *Service) branchChanges(ctx context.Context, repo, base, branch string) (*domain.BranchChanges, error) {
	lister, ok := s.forges.Changes("combine")
	if !ok {
		return nil, errors.New("no Combine connection that lists changes is configured")
	}
	ctx, cancel := context.WithTimeout(ctx, reviewFlagsTimeout)
	defer cancel()
	return lister.ListBranchChanges(ctx, repo, base, branch)
}

// matchReviewFlags returns what to flag in changes, nil if nothing.
func matchReviewFlags(patterns []string, changes *domain.BranchChanges) *reviewFlags {
	flags := &reviewFlags{Checked: true, Commit: changes.Commit, Unlisted: max(0, changes.TotalFiles-len(changes.Files))}
	matched, deleted, skips := 0, 0, 0
	for _, f := range changes.Files {
		kind := reviewKind(patterns, f.Path)
		out := reviewFlagFile{Path: f.Path, OldPath: f.OldPath, Status: f.Status, Kind: kind}
		out.DeletedTest = f.Status == "deleted" && kind == reviewKindTest
		if f.OldPath != "" && f.OldPath != f.Path {
			old := reviewKind(patterns, f.OldPath)
			out.DeletedTest = old == reviewKindTest && kind != reviewKindTest
			if kind == "" {
				out.Kind = old
			}
		}
		for _, l := range f.AddedLines {
			if skipLine.MatchString(l) || kind == reviewKindTest && skipCall.MatchString(l) {
				out.SkipLines++
			}
		}
		if f.LinesMissing && f.Status != "deleted" {
			flags.LinesUnchecked++
		}
		if out.Kind == "" && out.SkipLines == 0 {
			continue
		}
		matched++
		skips += out.SkipLines
		if out.DeletedTest {
			deleted++
		}
		if len(flags.Files) < maxReviewFlagFiles {
			flags.Files = append(flags.Files, out)
		} else {
			flags.FilesOmitted++
		}
	}
	if matched == 0 && flags.Unlisted == 0 && flags.LinesUnchecked == 0 {
		return nil
	}

	parts := []string{countNoun(matched, "file")}
	if deleted > 0 {
		parts = append(parts, countNoun(deleted, "test file")+" deleted")
	}
	if skips > 0 {
		parts = append(parts, countNoun(skips, "added line")+" skipping tests")
	}
	if flags.Unlisted > 0 {
		parts = append(parts, countNoun(flags.Unlisted, "more changed file")+" not checked")
	}
	if flags.LinesUnchecked > 0 {
		parts = append(parts, countNoun(flags.LinesUnchecked, "large file")+" checked by path only")
	}
	flags.Summary = "changes tests/CI: " + strings.Join(parts, ", ")
	return flags
}

func countNoun(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

// reviewKind returns the kind of file that name is, "" if no pattern matches.
func reviewKind(patterns []string, name string) string {
	matches := func(p string) bool { return matchPathPattern(p, name) }
	switch {
	case !slices.ContainsFunc(patterns, matches):
		return ""
	case slices.ContainsFunc(defaultTestPatterns, matches):
		return reviewKindTest
	case slices.ContainsFunc(defaultCIPatterns, matches):
		return reviewKindCI
	}
	return reviewKindOther
}

// matchPathPattern matches the slash-separated name against a pattern in which
// "**" stands for any number of directories. A pattern without a slash matches
// the file name in any directory; others match from the repository's root.
func matchPathPattern(pattern, name string) bool {
	if !strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, path.Base(name))
		return ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			if len(pattern) == 1 {
				return len(name) > 0 // "tests/**" is what is in tests
			}
			for i := range len(name) + 1 {
				if matchSegments(pattern[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, _ := path.Match(pattern[0], name[0]); !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}
	return len(name) == 0
}

// parseReviewFlags reads the review_flags setting: unset means the default
// patterns, an empty list none. With an error it returns the defaults.
func parseReviewFlags(raw json.RawMessage) ([]string, error) {
	defaults := slices.Concat(defaultTestPatterns, defaultCIPatterns)
	if len(raw) == 0 || domain.IsJSONNull(raw) {
		return defaults, nil
	}
	var patterns []string
	if err := json.Unmarshal(raw, &patterns); err != nil {
		return defaults, fmt.Errorf("%w: runtime config: review_flags must be a list of path patterns", domain.ErrValidation)
	}
	for _, p := range patterns {
		if _, err := path.Match(p, ""); err != nil || strings.TrimSpace(p) == "" {
			return defaults, fmt.Errorf("%w: runtime config: review_flags has a bad path pattern %q", domain.ErrValidation, p)
		}
		if strings.Count(p, "**") > 4 {
			return defaults, fmt.Errorf("%w: runtime config: review_flags pattern %q has more than four \"**\"", domain.ErrValidation, p)
		}
	}
	return patterns, nil
}

// checkReviewFlags checks the review_flags of a runtime config to be saved.
func checkReviewFlags(config json.RawMessage) error {
	var cfg struct {
		ReviewFlags json.RawMessage `json:"review_flags"`
	}
	if len(config) == 0 || json.Unmarshal(config, &cfg) != nil {
		return nil // not about review_flags
	}
	_, err := parseReviewFlags(cfg.ReviewFlags)
	return err
}

// reviewFlagSummary is the line about item's flags, empty if it has none.
func reviewFlagSummary(item *domain.WorkItem) string {
	flags, _ := decodeFieldsMap(item.Fields)[reviewFlagsField].(map[string]any)
	summary, _ := flags["summary"].(string)
	return cleanText(summary, 300)
}
