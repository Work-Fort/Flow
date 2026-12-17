// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestKeyFromName(t *testing.T) {
	for name, want := range map[string]string{
		"Flow SDLC":             "flow-sdlc",
		"  Dual-forge  SDLC! ":  "dual-forge-sdlc",
		"flow":                  "flow",
		"snake_case_name":       "snake_case_name",
		"__lead":                "lead",
		"_ x":                   "x",
		"_-foo":                 "foo",
		"-x":                    "x",
		"__":                    "fallback",
		"_ deploy":              "deploy",
		"prj_alpha":             "fallback",
		"TPL Builtin":           "tpl-builtin",
		"Ünïcode 2":             "n-code-2",
		"!!!":                   "fallback",
		"":                      "fallback",
		strings.Repeat("a", 80): strings.Repeat("a", MaxKeyLength-8),
	} {
		got := KeyFromName(name, "fallback")
		if got != want {
			t.Errorf("KeyFromName(%q) = %q, want %q", name, got, want)
		}
		if err := ValidateKey(got); err != nil {
			t.Errorf("KeyFromName(%q) = %q is not a valid key: %v", name, got, err)
		}
		if err := ValidateKey(KeyCandidate(got, 99)); err != nil {
			t.Errorf("suffixed key from %q is not valid: %v", name, err)
		}
	}
}

func TestValidateKey(t *testing.T) {
	for _, ok := range []string{"a", "flow-sdlc", "infra_queue", "v2", strings.Repeat("x", MaxKeyLength)} {
		if err := ValidateKey(ok); err != nil {
			t.Errorf("ValidateKey(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "_a", "Upper", "has space", "dot.ted", "prj_x", "tpl_builtin_access_request", "wi_1", "voc_a", "ins_b", "stp_c", "trn_d", strings.Repeat("x", MaxKeyLength+1)} {
		if err := ValidateKey(bad); !errors.Is(err, ErrValidation) {
			t.Errorf("ValidateKey(%q) = %v, want ErrValidation", bad, err)
		}
	}
}

func TestKeyCandidate(t *testing.T) {
	if got := KeyCandidate("flow", 1); got != "flow" {
		t.Errorf("first candidate = %q", got)
	}
	if got := KeyCandidate("flow", 3); got != "flow-3" {
		t.Errorf("third candidate = %q", got)
	}
}

func TestDeriveKey(t *testing.T) {
	taken := map[string]bool{"flow": true, "flow-2": true}
	got, err := DeriveKey("Flow", "fallback", func(k string) bool { return taken[k] })
	if err != nil || got != "flow-3" {
		t.Errorf("DeriveKey = %q, %v; want flow-3", got, err)
	}
	got, err = DeriveKey("_ x", "fallback", func(string) bool { return false })
	if err != nil || got != "x" {
		t.Errorf("DeriveKey(_ x) = %q, %v; want x", got, err)
	}
	if _, err := DeriveKey("!!!", "-bad", func(string) bool { return false }); !errors.Is(err, ErrValidation) {
		t.Errorf("DeriveKey with an invalid fallback = %v, want ErrValidation", err)
	}
}
