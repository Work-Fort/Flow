// SPDX-License-Identifier: Apache-2.0
package bundle

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
)

const (
	person     = flowv1.ExportTextFindingKind_EXPORT_TEXT_FINDING_KIND_PERSON
	agent      = flowv1.ExportTextFindingKind_EXPORT_TEXT_FINDING_KIND_AGENT
	channel    = flowv1.ExportTextFindingKind_EXPORT_TEXT_FINDING_KIND_CHANNEL
	repository = flowv1.ExportTextFindingKind_EXPORT_TEXT_FINDING_KIND_REPOSITORY

	maxExcerpt = 240
)

// known is a name of something in the fort.
type known struct {
	text string
	kind flowv1.ExportTextFindingKind
	slot string
	// exact: only with the same capitals, as the word could be another one.
	exact bool
}

// names returns what the fort knows, the longest first.
func (s Share) names(x *Exported) []known {
	var out []known
	add := func(text string, kind flowv1.ExportTextFindingKind, slot string, exact bool) {
		if text = strings.TrimSpace(text); utf8.RuneCountInString(text) >= 2 {
			out = append(out, known{text, kind, slot, exact || utf8.RuneCountInString(text) < 4})
		}
	}
	// Who is named as an approver is the role that takes their place.
	approver := map[string]string{}
	for _, st := range s.Template.Steps {
		if a := st.Approval; a != nil {
			for _, who := range a.AllowedApprovers {
				role := a.ApproverRoleID
				if role == "" {
					role = namedApprovers(st.ID)
				}
				approver[strings.ToLower(strings.TrimPrefix(who, "@"))] = x.slots[[2]string{"role", role}]
			}
		}
	}
	for _, p := range s.Principals {
		kind, slot := person, ""
		if p.Kind == "agent" {
			kind = agent
		}
		for _, id := range []string{p.Principal, p.Username, p.DisplayName} {
			if slot == "" && id != "" {
				if slot = x.slots[[2]string{"agent", id}]; slot == "" {
					slot = approver[strings.ToLower(id)]
				}
			}
		}
		add(p.Principal, kind, slot, true)
		add(p.Username, kind, slot, false)
		add(p.DisplayName, kind, slot, false)
		if words := strings.Fields(p.DisplayName); kind == person && len(words) > 1 {
			for _, w := range words {
				if utf8.RuneCountInString(w) > 2 {
					add(w, kind, slot, true)
				}
			}
		}
	}
	place := func(name string, kind flowv1.ExportTextFindingKind) {
		name = strings.TrimSpace(name)
		if kind == repository {
			add(name, kind, "", false)
			// Just its own name is also a common word, unless it is put together.
			if own := name[strings.LastIndex(name, "/")+1:]; own != name && strings.ContainsAny(own, "-_.") {
				add(own, kind, "", false)
			}
			return
		}
		bare := strings.TrimPrefix(name, "#")
		if bare == "" {
			return
		}
		slot := x.slots[[2]string{"channel", name}]
		add("#"+bare, kind, slot, false)
		if strings.ContainsAny(bare, "-_") {
			add(bare, kind, slot, false)
		}
	}
	for id := range x.slots {
		if id[0] == "channel" {
			place(id[1], channel)
		}
	}
	for _, h := range s.Template.IntegrationHooks {
		places(h.Config, place)
	}
	if s.Instance != nil {
		for _, c := range s.Instance.IntegrationConfigs {
			places(c.Config, place)
		}
		for _, r := range s.Instance.Rules {
			for _, a := range r.Do {
				if a.Post != nil {
					place(a.Post.Channel, channel)
				}
				if a.GateCard != nil {
					place(a.GateCard.Channel, channel)
				}
			}
		}
	}
	slices.SortStableFunc(out, func(a, b known) int { return len(b.text) - len(a.text) })
	return out
}

// places calls found for every channel and repository in the settings raw.
func places(raw json.RawMessage, found func(string, flowv1.ExportTextFindingKind)) {
	var doc any
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return
	}
	var walk func(v any, key string)
	walk = func(v any, key string) {
		switch v := v.(type) {
		case map[string]any:
			for k, v := range v {
				walk(v, strings.ToLower(k))
			}
		case []any:
			for _, v := range v {
				walk(v, key)
			}
		case string:
			switch {
			case strings.Contains(v, "{{"):
			case strings.Contains(key, "channel"):
				found(v, channel)
			case strings.Contains(key, "repo"):
				found(v, repository)
			}
		}
	}
	walk(doc, "")
}

// forms are found by how they look.
var forms = []struct {
	re   *regexp.Regexp
	kind flowv1.ExportTextFindingKind
}{
	{regexp.MustCompile(`(?i)\bhttps?://[^\s<>"'()\[\]{}]+`), flowv1.ExportTextFindingKind_EXPORT_TEXT_FINDING_KIND_URL},
	{regexp.MustCompile(`[\p{L}\d._%+-]+@[\p{L}\d-]+(?:\.[\p{L}\d-]+)+`), flowv1.ExportTextFindingKind_EXPORT_TEXT_FINDING_KIND_EMAIL},
	{regexp.MustCompile(`@\p{L}[\p{L}\d_.-]*`), person},
	{regexp.MustCompile(`#\p{L}[\p{L}\d_-]*`), channel},
}

// exampleHostRE matches an address at a domain that belongs to nobody (RFC 2606).
var exampleHostRE = regexp.MustCompile(`(?i)(//|[@.])example\.(com|net|org)([/:?#]|$)`)

var placeholderRE = regexp.MustCompile(`\{\{[^"{}]*\}\}`)

type span struct {
	start, end int
	known
}

// find lists the texts of b that seem to name something in the fort.
func find(b *flowv1.WorkflowBundle, names []known) []*flowv1.ExportTextFinding {
	var out []*flowv1.ExportTextFinding
	for _, t := range texts(b) {
		text := t.get()
		seen := map[string]bool{}
		for _, s := range spans(text, names) {
			matched := text[s.start:s.end]
			if seen[matched] {
				continue
			}
			seen[matched] = true
			out = append(out, &flowv1.ExportTextFinding{
				Location: t.location, MatchedText: matched, Kind: s.kind, SuggestedSlotKey: s.slot, Excerpt: excerpt(text, s.start, s.end),
			})
		}
	}
	return out
}

// spans returns the names in text in their order, and never two for the same letters.
func spans(text string, names []known) []span {
	var all []span
	for _, f := range forms {
		for _, at := range f.re.FindAllStringIndex(text, -1) {
			s := span{at[0], at[0] + len(strings.TrimRight(text[at[0]:at[1]], ".,;:!?*_~`-")), known{kind: f.kind}}
			if f.kind != person && f.kind != channel {
				if !exampleHostRE.MatchString(text[s.start:s.end]) {
					all = append(all, s)
				}
				continue
			}
			if !boundary(text, s.start, s.end) {
				continue
			}
			for _, n := range names {
				if bare := text[s.start+1 : s.end]; strings.EqualFold(strings.TrimPrefix(n.text, "#"), bare) && (n.kind == channel) == (f.kind == channel) && n.kind != repository {
					s.known = n
					break
				}
			}
			all = append(all, s)
		}
	}
	lower := strings.ToLower(text)
	for _, n := range names {
		in, name := text, n.text
		if l := strings.ToLower(name); !n.exact && len(lower) == len(text) {
			in, name = lower, l
		}
		for from := 0; ; {
			i := strings.Index(in[from:], name)
			if i < 0 {
				break
			}
			start := from + i
			from = start + len(name)
			if boundary(text, start, from) {
				all = append(all, span{start, from, n})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b span) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	skip := placeholderRE.FindAllStringIndex(text, -1)
	var out []span
	end := 0
	for _, s := range all {
		if s.start < end || slices.ContainsFunc(skip, func(p []int) bool { return s.start < p[1] && p[0] < s.end }) {
			continue
		}
		out, end = append(out, s), s.end
	}
	return out
}

// boundary reports whether text[start:end] isn't a part of a longer word.
func boundary(text string, start, end int) bool {
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }
	before, _ := utf8.DecodeLastRuneInString(text[:start])
	after, _ := utf8.DecodeRuneInString(text[end:])
	return (start == 0 || !word(before)) && (end == len(text) || !word(after))
}

// excerpt is text[start:end] with what is around it.
func excerpt(text string, start, end int) string {
	match := []rune(text[start:end])
	if len(match) >= maxExcerpt {
		return string(match[:maxExcerpt])
	}
	before, after := []rune(text[:start]), []rune(text[end:])
	room := maxExcerpt - len(match)
	left := min(len(before), max(room/2, room-len(after)))
	right := min(len(after), room-left)
	return string(before[len(before)-left:]) + string(match) + string(after[:right])
}
