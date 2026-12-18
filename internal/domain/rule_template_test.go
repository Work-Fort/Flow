// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"testing"
)

func TestRuleTemplate_Truncate(t *testing.T) {
	scope := map[string]any{
		"sha":    "0123456789abcdef0123456789abcdef01234567",
		"emoji":  "héllo 🚀 wörld",
		"short":  "abc",
		"source": map[string]any{"fields": map[string]any{"n": "4", "neg": "-2", "bad": "x", "num": float64(2)}},
	}
	for in, want := range map[string]string{
		"{{sha | truncate(8)}}":                       "01234567",
		"{{sha|truncate( 8 )}}":                       "01234567",
		"{{sha | truncate('8')}}":                     "01234567",
		`{{sha | truncate("8")}}`:                     "01234567",
		"{{emoji | truncate(7)}}":                     "héllo 🚀",
		"{{emoji | truncate(2)}}":                     "hé",
		"{{short | truncate(10)}}":                    "abc",
		"{{short | truncate(3)}}":                     "abc",
		"{{short | truncate(0)}}":                     "",
		"[{{missing | truncate(4)}}]":                 "[]",
		"{{sha | truncate(source.fields.n)}}":         "0123",
		"{{sha | truncate(source.fields.num)}}":       "01",
		"{{short | truncate(source.fields.neg)}}":     "abc",
		"{{short | truncate(source.fields.bad)}}":     "abc",
		"{{short | truncate(source.fields.missing)}}": "abc",
		"{{sha | truncate(4) | upper}}":               "0123",
		"{{missing | default('none') | truncate(2)}}": "no",
	} {
		tmpl, err := ParseRuleTemplate(in)
		if err != nil {
			t.Errorf("parse %q: %v", in, err)
			continue
		}
		if got := tmpl.Render(scope); got != want {
			t.Errorf("render %q = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{
		"{{sha | truncate(-1)}}", "{{sha | truncate('-1')}}", "{{sha | truncate(1.5)}}", "{{sha | truncate('1.5')}}",
		"{{sha | truncate(8abc)}}", "{{sha | truncate('abc')}}", "{{sha | truncate('')}}", "{{sha | truncate('+8')}}",
		"{{sha | truncate}}", "{{sha | truncate(1, 2)}}", "{{8abc}}",
	} {
		if _, err := ParseRuleTemplate(bad); !errors.Is(err, ErrValidation) {
			t.Errorf("parse %q = %v, want a validation error", bad, err)
		}
	}
}

func TestRuleTemplate_NumberLiterals(t *testing.T) {
	tmpl, err := ParseRuleTemplate("{{42}}|{{missing | default(7)}}")
	if err != nil {
		t.Fatal(err)
	}
	if got := tmpl.Render(map[string]any{}); got != "42|7" {
		t.Fatalf("render = %q", got)
	}
}
