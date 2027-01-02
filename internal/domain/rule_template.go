// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// RuleTemplate is a parsed rule text template: text with {{ ... }}
// placeholders. A placeholder is a value followed by filters:
//
//	{{tag}}  {{item.id}}  {{event.number}}  {{"literal"}}
//	{{tag | trimPrefix(strip_prefix) | code}}
//
// Values are dotted names looked up in the run's scope (see RuleEventFields
// and the scope maps event, source, created, item, instance, vars), or quoted
// strings or unsigned integers. Unknown names render as "". Filters:
// trimPrefix(x), trimSuffix(x), default(x), truncate(n) (at most n
// characters), lower, upper, trim and code (inline code, safe for chat).
type RuleTemplate struct {
	parts []templatePart
}

type templatePart struct {
	text string // literal text when pipe is nil
	pipe *templatePipe
}

type templatePipe struct {
	value   templateArg
	filters []templateFilter
}

type templateArg struct {
	literal string
	path    []string // nil for a literal
}

type templateFilter struct {
	name string
	args []templateArg
}

// ruleTemplateFilters maps each filter to its number of arguments.
var ruleTemplateFilters = map[string]int{
	"trimPrefix": 1, "trimSuffix": 1, "default": 1, "truncate": 1,
	"lower": 0, "upper": 0, "trim": 0, "code": 0,
}

// ParseRuleTemplate parses s.
func ParseRuleTemplate(s string) (*RuleTemplate, error) {
	t := &RuleTemplate{}
	for s != "" {
		open := strings.Index(s, "{{")
		if open < 0 {
			if strings.Contains(s, "}}") {
				return nil, fmt.Errorf("%w: template has \"}}\" without \"{{\"", ErrValidation)
			}
			t.parts = append(t.parts, templatePart{text: s})
			break
		}
		if strings.Contains(s[:open], "}}") {
			return nil, fmt.Errorf("%w: template has \"}}\" without \"{{\"", ErrValidation)
		}
		if open > 0 {
			t.parts = append(t.parts, templatePart{text: s[:open]})
		}
		rest := s[open+2:]
		end := strings.Index(rest, "}}")
		if end < 0 {
			return nil, fmt.Errorf("%w: template has \"{{\" without \"}}\"", ErrValidation)
		}
		pipe, err := parsePipe(rest[:end])
		if err != nil {
			return nil, fmt.Errorf("%w: template {{%s}}: %v", ErrValidation, rest[:end], err)
		}
		t.parts = append(t.parts, templatePart{pipe: pipe})
		s = rest[end+2:]
	}
	return t, nil
}

type pipeLexer struct {
	s   string
	pos int
}

func (l *pipeLexer) skip() {
	for l.pos < len(l.s) && unicode.IsSpace(rune(l.s[l.pos])) {
		l.pos++
	}
}

func (l *pipeLexer) peek() byte {
	l.skip()
	if l.pos < len(l.s) {
		return l.s[l.pos]
	}
	return 0
}

func (l *pipeLexer) ident() (string, error) {
	l.skip()
	start := l.pos
	for l.pos < len(l.s) {
		c := l.s[l.pos]
		if c == '_' || c == '-' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' && l.pos > start {
			l.pos++
			continue
		}
		break
	}
	if start == l.pos {
		return "", fmt.Errorf("expected a name at %q", l.s[start:])
	}
	return l.s[start:l.pos], nil
}

func (l *pipeLexer) arg() (templateArg, error) {
	switch c := l.peek(); c {
	case '"', '\'':
		end := strings.IndexByte(l.s[l.pos+1:], c)
		if end < 0 {
			return templateArg{}, fmt.Errorf("unterminated string")
		}
		lit := l.s[l.pos+1 : l.pos+1+end]
		l.pos += end + 2
		return templateArg{literal: lit}, nil
	case 0:
		return templateArg{}, fmt.Errorf("expected a value")
	}
	if isNumberStart(l.s[l.pos:]) {
		start := l.pos
		if l.s[l.pos] == '-' {
			l.pos++ // kept so that filters can reject it
		}
		for l.pos < len(l.s) && l.s[l.pos] >= '0' && l.s[l.pos] <= '9' {
			l.pos++
		}
		if l.pos < len(l.s) && isIdentByte(l.s[l.pos]) {
			return templateArg{}, fmt.Errorf("malformed number at %q", l.s[start:])
		}
		return templateArg{literal: l.s[start:l.pos]}, nil
	}
	var path []string
	for {
		name, err := l.ident()
		if err != nil {
			return templateArg{}, err
		}
		path = append(path, name)
		if l.pos < len(l.s) && l.s[l.pos] == '.' {
			l.pos++
			continue
		}
		return templateArg{path: path}, nil
	}
}

func parsePipe(s string) (*templatePipe, error) {
	l := &pipeLexer{s: s}
	v, err := l.arg()
	if err != nil {
		return nil, err
	}
	p := &templatePipe{value: v}
	for l.peek() == '|' {
		l.pos++
		name, err := l.ident()
		if err != nil {
			return nil, err
		}
		n, ok := ruleTemplateFilters[name]
		if !ok {
			return nil, fmt.Errorf("unknown filter %q", name)
		}
		f := templateFilter{name: name}
		if l.peek() == '(' {
			l.pos++
			for l.peek() != ')' {
				a, err := l.arg()
				if err != nil {
					return nil, err
				}
				f.args = append(f.args, a)
				if l.peek() == ',' {
					l.pos++
				} else if l.peek() != ')' {
					return nil, fmt.Errorf("expected ',' or ')' in %s(...)", name)
				}
			}
			l.pos++
		}
		if len(f.args) != n {
			return nil, fmt.Errorf("filter %s takes %d argument(s)", name, n)
		}
		if name == "truncate" && f.args[0].path == nil {
			if _, ok := runeCount(f.args[0].literal); !ok {
				return nil, fmt.Errorf("truncate takes a non-negative integer, not %q", f.args[0].literal)
			}
		}
		p.filters = append(p.filters, f)
	}
	if l.peek() != 0 {
		return nil, fmt.Errorf("unexpected %q", l.s[l.pos:])
	}
	return p, nil
}

// Render renders the template over scope.
func (t *RuleTemplate) Render(scope map[string]any) string {
	var b strings.Builder
	for _, p := range t.parts {
		if p.pipe == nil {
			b.WriteString(p.text)
			continue
		}
		v := p.pipe.value.resolve(scope)
		for _, f := range p.pipe.filters {
			var a string
			if len(f.args) > 0 {
				a = f.args[0].resolve(scope)
			}
			switch f.name {
			case "trimPrefix":
				v = strings.TrimPrefix(v, a)
			case "trimSuffix":
				v = strings.TrimSuffix(v, a)
			case "default":
				if v == "" {
					v = a
				}
			case "lower":
				v = strings.ToLower(v)
			case "upper":
				v = strings.ToUpper(v)
			case "trim":
				v = strings.TrimSpace(v)
			case "truncate":
				if n, ok := runeCount(a); ok {
					v = truncateRunes(v, n)
				}
			case "code":
				v = inlineCode(v)
			}
		}
		b.WriteString(v)
	}
	return b.String()
}

// Names returns the names that the template looks up, each split at its dots.
func (t *RuleTemplate) Names() [][]string {
	var out [][]string
	for _, p := range t.parts {
		if p.pipe == nil {
			continue
		}
		args := []templateArg{p.pipe.value}
		for _, f := range p.pipe.filters {
			args = append(args, f.args...)
		}
		for _, a := range args {
			if a.path != nil {
				out = append(out, a.path)
			}
		}
	}
	return out
}

// runeCount parses a truncate argument: a non-negative decimal integer.
func runeCount(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "+-") {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// truncateRunes returns s cut to at most n runes.
func truncateRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// isNumberStart reports whether s starts with a decimal integer, optionally
// negative.
func isNumberStart(s string) bool {
	s = strings.TrimPrefix(s, "-")
	return s != "" && s[0] >= '0' && s[0] <= '9'
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '-' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// RenderRuleTemplate parses and renders s; a template that doesn't parse
// renders as written.
func RenderRuleTemplate(s string, scope map[string]any) string {
	t, err := ParseRuleTemplate(s)
	if err != nil {
		return s
	}
	return t.Render(scope)
}

func (a templateArg) resolve(scope map[string]any) string {
	if a.path == nil {
		return a.literal
	}
	var cur any = scope
	for _, name := range a.path {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[name]
	}
	return scalarString(cur)
}

func scalarString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case func() string: // worked out when used
		return x()
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case map[string]any, []any:
		return ""
	}
	return fmt.Sprint(v)
}

// inlineCode renders untrusted text as bounded inline code without
// control characters, so links, mentions and markup in it stay inert.
func inlineCode(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == unicode.ReplacementChar:
			return -1
		case r == '`':
			return '\''
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:199]) + "…"
	}
	if s == "" {
		return "(unknown)"
	}
	return "`" + s + "`"
}
