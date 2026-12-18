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
// strings. Unknown names render as "". Filters: trimPrefix(x), trimSuffix(x),
// default(x), lower, upper, trim and code (inline code, safe for chat).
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
	"trimPrefix": 1, "trimSuffix": 1, "default": 1,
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
			case "code":
				v = inlineCode(v)
			}
		}
		b.WriteString(v)
	}
	return b.String()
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
