// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	toneNeutral = "neutral"
	toneInfo    = "info"
	toneSuccess = "success"
	toneWarning = "warning"
	toneDanger  = "danger"
)

// Limits above which a diagram is omitted. maxMermaidChars matches Sharkfin's
// MAX_MERMAID_CHARS, which counts UTF-16 code units.
const (
	maxDiagramSteps = 50
	maxDiagramEdges = 200
	maxMermaidChars = 10_000
)

var negativeStepWords = []string{"denied", "declined", "rejected", "revoked", "failed", "cancelled", "canceled", "superseded", "dropped"}

// actionStepIDs are steps that wait for someone's action although they are
// a template's first task step (warning, not neutral).
var actionStepIDs = map[string]bool{"stp_ha_open": true}

// blockedLabelTokens are sequences Sharkfin's pre-render blocklist refuses.
var blockedLabelTokens = regexp.MustCompile(`(?i)!\[|@\{|url\(|image-set\(|@import|themecss|%%\{|\$\$`)

// refTemplate is a template indexed for reference resolution.
type refTemplate struct {
	id          string
	key         string
	full        *domain.WorkflowTemplate
	name        string
	ordered     []domain.Step // by position
	steps       map[string]domain.Step
	transitions []domain.Transition
	hasOutgoing map[string]bool
	labels      map[string]string // step ID to sanitized label, built lazily
}

func newRefTemplate(t *domain.WorkflowTemplate) *refTemplate {
	tpl := &refTemplate{
		id:          t.ID,
		key:         t.Key,
		full:        t,
		name:        t.Name,
		ordered:     slices.Clone(t.Steps),
		steps:       make(map[string]domain.Step, len(t.Steps)),
		transitions: t.Transitions,
		hasOutgoing: make(map[string]bool, len(t.Steps)),
	}
	slices.SortStableFunc(tpl.ordered, func(a, b domain.Step) int { return a.Position - b.Position })
	for _, s := range t.Steps {
		tpl.steps[s.ID] = s
	}
	for _, tr := range t.Transitions {
		tpl.hasOutgoing[tr.FromStepID] = true
	}
	return tpl
}

// negativeStep reports whether step is named like an outcome in which the work
// was not done.
func negativeStep(step domain.Step) bool {
	words := strings.ToLower(step.Key + " " + step.Name)
	return slices.ContainsFunc(negativeStepWords, func(w string) bool { return strings.Contains(words, w) })
}

// stepTone derives a tone from where a step sits in the template topology.
func (t *refTemplate) stepTone(step domain.Step) string {
	switch {
	case domain.IsBlockedStep(step.ID):
		return toneDanger
	case step.Type == domain.StepTypeGate, actionStepIDs[step.ID]:
		return toneWarning
	case len(t.ordered) > 0 && t.ordered[0].ID == step.ID:
		return toneNeutral
	case !t.hasOutgoing[step.ID]:
		if negativeStep(step) {
			return toneDanger
		}
		return toneSuccess
	default:
		return toneInfo
	}
}

// diagram renders the template as a one-line Mermaid flowchart, highlighting
// activeStepID and activeTransitionID when non-empty. It returns "" when the
// template or the rendered text exceeds the size limits.
func (t *refTemplate) diagram(activeStepID, activeTransitionID string) string {
	if len(t.ordered) == 0 || len(t.ordered) > maxDiagramSteps || len(t.transitions) > maxDiagramEdges {
		return ""
	}
	if t.labels == nil {
		t.labels = make(map[string]string, len(t.ordered))
		for _, s := range t.ordered {
			t.labels[s.ID] = mermaidLabel(s.Name)
		}
	}

	var b strings.Builder
	b.WriteString("flowchart LR")
	nodes := make(map[string]string, len(t.ordered))
	for i, s := range t.ordered {
		node := "s" + strconv.Itoa(i)
		nodes[s.ID] = node
		open, closing := `["`, `"]`
		switch {
		case s.ID == activeStepID:
			open, closing = `[["`, `"]]`
		case s.Type == domain.StepTypeGate:
			open, closing = `{"`, `"}`
		}
		b.WriteString("; " + node + open + t.labels[s.ID] + closing)
	}

	// Edges are unlabeled, so parallel transitions collapse into one, drawn
	// thick if any of them is active.
	var edges [][2]string
	thick := map[[2]string]bool{}
	for _, tr := range t.transitions {
		from, fromOK := nodes[tr.FromStepID]
		to, toOK := nodes[tr.ToStepID]
		if !fromOK || !toOK {
			continue
		}
		edge := [2]string{from, to}
		if _, ok := thick[edge]; !ok {
			edges = append(edges, edge)
		}
		thick[edge] = thick[edge] || tr.ID == activeTransitionID
	}
	for _, e := range edges {
		arrow := " --> "
		if thick[e] {
			arrow = " ==> "
		}
		b.WriteString("; " + e[0] + arrow + e[1])
	}

	out := b.String()
	if len(utf16.Encode([]rune(out))) > maxMermaidChars {
		return ""
	}
	return out
}

// mermaidLabel makes a step name safe inside a double-quoted Mermaid label.
func mermaidLabel(name string) string {
	// A name this long cannot fit in a diagram, and skipping it bounds the
	// repeated replacement below.
	if len(name) > maxMermaidChars {
		return strings.Repeat("x", maxMermaidChars)
	}
	s := strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("\"\\<>;`", r):
			return -1
		case unicode.IsControl(r) || r == ' ' || r == ' ':
			return ' '
		}
		return r
	}, name)
	// Removing one token can join its neighbors into another, so repeat
	// until nothing changes.
	for {
		next := blockedLabelTokens.ReplaceAllString(s, "")
		if next == s {
			break
		}
		s = next
	}
	if s = strings.TrimSpace(s); s == "" {
		return "step"
	}
	return s
}
