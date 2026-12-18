// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
)

func testCert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestAgentProviderPatch(t *testing.T) {
	cert := testCert(t)
	const key = "sk-test-zzsecretzz"
	type m = map[string]string
	apply := func(kind AgentProviderKind, f m) (*AgentProvider, error) {
		p := &AgentProvider{Kind: kind}
		patch := &AgentProviderPatch{}
		for k, v := range f {
			switch k {
			case "name":
				patch.Name = &v
			case "model":
				patch.Model = &v
			case "url":
				patch.BaseURL = &v
			case "auth":
				patch.Auth = (*AgentProviderAuth)(&v)
			case "ca":
				patch.CACert = &v
			case "secret":
				patch.Secret = (*Secret)(&v)
			}
		}
		return p, patch.Apply(p)
	}
	for name, tc := range map[string]struct {
		kind AgentProviderKind
		f    m
		want string // error text; empty means valid
	}{
		"anthropic":           {"anthropic", m{"name": "work", "model": "claude", "secret": key}, ""},
		"anthropic gateway":   {"anthropic", m{"name": "work", "model": "claude", "secret": key, "url": "https://gw.example", "ca": cert + "\n" + cert}, ""},
		"bearer gateway":      {"anthropic", m{"name": "work", "model": "claude", "secret": key, "url": "https://gw.example", "auth": "bearer"}, ""},
		"keyless gateway":     {"anthropic", m{"name": "work", "model": "claude", "url": "http://localhost:8080"}, ""},
		"local":               {"openai_compatible", m{"name": "My Mac", "model": "qwen3:32b", "url": "http://localhost:11434/v1"}, ""},
		"sign-in, secret":     {"claude", m{"name": "n", "model": "c", "secret": key}, "do not accept a secret"},
		"sign-in, url":        {"antigravity", m{"name": "n", "model": "c", "url": "http://h"}, "not base_url"},
		"sign-in, auth":       {"github_copilot", m{"name": "n", "model": "c", "auth": "bearer"}, "not auth"},
		"sign-in, ca":         {"claude", m{"name": "n", "model": "c", "ca": cert}, "not ca_cert"},
		"sign-in, no model":   {"claude", m{"name": "n"}, "model is required"},
		"unknown kind":        {"gemini", m{}, "kind must be"},
		"no kind":             {"", m{}, "kind must be"},
		"no name":             {"anthropic", m{"model": "c", "secret": key}, "name is required"},
		"name like an id":     {"anthropic", m{"name": "prv_1", "model": "c", "secret": key}, "name must not start"},
		"two-line name":       {"anthropic", m{"name": "a\nb", "model": "c", "secret": key}, "name must be one line"},
		"no model":            {"anthropic", m{"name": "n", "secret": key}, "model is required"},
		"no key":              {"anthropic", m{"name": "n", "model": "c"}, "secret is required"},
		"no key, own address": {"anthropic", m{"name": "n", "model": "c", "url": "https://API.anthropic.com/"}, "secret is required"},
		"unknown auth":        {"anthropic", m{"name": "n", "model": "c", "secret": key, "auth": "zzsecretzz"}, "auth must be"},
		"auth, other kind":    {"openai_compatible", m{"name": "n", "model": "c", "url": "http://h", "auth": "bearer"}, "auth can only"},
		"no url":              {"openai_compatible", m{"name": "n", "model": "c"}, "base_url is required"},
		"subscription":        {"anthropic", m{"name": "n", "model": "c", "secret": "sk-ant-oat01-zzsecretzz"}, "subscription"},
		"subscription, other": {"openai_compatible", m{"name": "n", "model": "c", "url": "http://h", "secret": `{"claudeAiOauth":"zzsecretzz"}`}, "subscription"},
		"two-line key":        {"anthropic", m{"name": "n", "model": "c", "secret": key + "\n"}, "secret must be one line"},
		"non-ascii key":       {"anthropic", m{"name": "n", "model": "c", "secret": key + "é"}, "secret must be one line"},
		"ftp":                 {"openai_compatible", m{"name": "n", "model": "c", "url": "ftp://h"}, "http(s)"},
		"no host":             {"openai_compatible", m{"name": "n", "model": "c", "url": "http:///v1"}, "http(s)"},
		"user info":           {"openai_compatible", m{"name": "n", "model": "c", "url": "http://u:zzsecretzz@h"}, "user name"},
		"broken url":          {"openai_compatible", m{"name": "n", "model": "c", "url": "http://u:zzsecretzz@h:x%"}, "http(s)"},
		"query":               {"openai_compatible", m{"name": "n", "model": "c", "url": "http://h?key=zzsecretzz"}, "query"},
		"port":                {"openai_compatible", m{"name": "n", "model": "c", "url": "http://h:70000"}, "port"},
		"ca garbage":          {"anthropic", m{"name": "n", "model": "c", "secret": key, "ca": "zzsecretzz"}, "PEM"},
		"ca with a key": {"anthropic", m{"name": "n", "model": "c", "secret": key,
			"ca": cert + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}))}, "PEM"},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := apply(tc.kind, tc.f)
			if tc.want != "" {
				if !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "zzsecretzz") {
					t.Fatalf("err = %v, want %q without the secret", err, tc.want)
				}
				if p.Name != "" || p.Generation != 0 {
					t.Error("a refused patch changed the provider")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.BaseURL != tc.f["url"] || p.Secret.Reveal() != tc.f["secret"] || p.Generation != 1 || p.Status != AgentProviderReady {
				t.Errorf("provider = %+v", p)
			}
			wantAuth := tc.f["auth"]
			if wantAuth == "" && tc.kind == AgentProviderAnthropic {
				wantAuth = "api_key"
			}
			if string(p.Auth) != wantAuth {
				t.Errorf("auth = %q, want %q", p.Auth, wantAuth)
			}
			if tc.f["ca"] != "" && p.CACert != cert+cert {
				t.Errorf("ca_cert = %q", p.CACert)
			}
			if strings.Contains(fmt.Sprintf("%v %+v %#v", p, p, p), key) {
				t.Error("formatting reveals the secret")
			}
		})
	}
}

func TestAgentProvider_SignInKinds(t *testing.T) {
	for _, kind := range []AgentProviderKind{AgentProviderClaude, AgentProviderAntigravity, AgentProviderGitHubCopilot} {
		t.Run(string(kind), func(t *testing.T) {
			name, model := "sub", "m"
			p := &AgentProvider{ID: "prv_1", Kind: kind}
			if err := (&AgentProviderPatch{Name: &name, Model: &model}).Apply(p); err != nil {
				t.Fatal(err)
			}
			if !kind.IsSignIn() || kind.InitialStatus() != AgentProviderSignInRequired || p.SignInVolumeName() != "workfort-signin-prv_1" {
				t.Errorf("sign-in = %v, initial status = %s, volume = %q", kind.IsSignIn(), kind.InitialStatus(), p.SignInVolumeName())
			}
			si, ok := kind.SignIn()
			if !ok || si.ACPMode == "" || si.ModelEnv == "" || !strings.HasPrefix(si.Mount, "/state/") || len(si.IsolatedSubfolders) == 0 {
				t.Errorf("settings = %+v, %v", si, ok)
			}
			// Renaming or a new model does not make a new generation or change
			// the status: only signing in does.
			p.Status = AgentProviderSignInRequired
			name, model = "renamed", "m2"
			if err := (&AgentProviderPatch{Name: &name, Model: &model}).Apply(p); err != nil {
				t.Fatal(err)
			}
			if p.Generation != 0 || p.Status != AgentProviderSignInRequired || p.Name != name || p.Model != model {
				t.Errorf("after update = %+v", p)
			}
		})
	}
	for _, kind := range []AgentProviderKind{AgentProviderAnthropic, AgentProviderOpenAICompatible} {
		p := &AgentProvider{ID: "prv_1", Kind: kind}
		if _, ok := kind.SignIn(); ok || kind.IsSignIn() || kind.InitialStatus() != AgentProviderReady || p.SignInVolumeName() != "" {
			t.Errorf("%s is treated as a sign-in kind", kind)
		}
	}
}

func TestAgentProvider_SignInTable(t *testing.T) {
	want := map[AgentProviderKind][3]string{
		AgentProviderClaude:        {"claude", "ANTHROPIC_MODEL", "/state/claude"},
		AgentProviderAntigravity:   {"agy", "AGY_CLI_MODEL", "/state/gemini"},
		AgentProviderGitHubCopilot: {"copilot", "COPILOT_MODEL", "/state/copilot"},
	}
	for kind, w := range want {
		si, _ := kind.SignIn()
		if got := [3]string{si.ACPMode, si.ModelEnv, si.Mount}; got != w {
			t.Errorf("%s = %v, want %v", kind, got, w)
		}
		for _, sub := range si.IsolatedSubfolders {
			if strings.HasPrefix(sub, "/") || strings.Contains(sub, "..") {
				t.Errorf("%s: subfolder %q must be relative", kind, sub)
			}
		}
	}
	if c, _ := AgentProviderGitHubCopilot.SignIn(); c.Env["ADJUTANT_COPILOT_CONFIG_DIR"] != "/state/copilot" {
		t.Errorf("copilot env = %v", c.Env)
	}
}

func TestAgentProviderPatch_ClearsRejection(t *testing.T) {
	str := func(s string) *string { return &s }
	secret, bearer, same := Secret("k"), AgentProviderAuthBearer, AgentProviderAuthAPIKey
	for name, tc := range map[string]struct {
		patch AgentProviderPatch
		clear bool
	}{
		"new key":       {AgentProviderPatch{Secret: &secret}, true},
		"base url":      {AgentProviderPatch{BaseURL: str("http://other")}, true},
		"auth":          {AgentProviderPatch{Auth: &bearer}, true},
		"ca":            {AgentProviderPatch{CACert: str("")}, true},
		"name":          {AgentProviderPatch{Name: str("n2")}, false},
		"model":         {AgentProviderPatch{Model: str("m2")}, false},
		"same settings": {AgentProviderPatch{BaseURL: str("http://h"), Auth: &same}, false},
	} {
		p := AgentProvider{Name: "n", Kind: AgentProviderAnthropic, Model: "m", BaseURL: "http://h", Auth: AgentProviderAuthAPIKey,
			CACert: "pem", Secret: "k", Generation: 4, Status: AgentProviderKeyRejected}
		if err := tc.patch.Apply(&p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cleared := p.Status == AgentProviderReady; cleared != tc.clear || (p.Generation == 5) != tc.clear {
			t.Errorf("%s: status %s, generation %d", name, p.Status, p.Generation)
		}
	}
}
