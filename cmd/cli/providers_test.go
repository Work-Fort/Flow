// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLI_Providers(t *testing.T) {
	var last string // latest request that is not the list
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := map[string]any{"id": "prv_1", "name": "work", "kind": "anthropic", "model": "claude", "is_default": true, "has_secret": true, "status": "key_rejected", "status_changed_at": "2026-12-16T01:02:03Z"}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]any{p})
			return
		}
		body, _ := io.ReadAll(r.Body)
		last = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(string(body))
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(p)
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tok, key, empty := file("tok", "flk_x"), file("key", "sk-key\n"), file("empty", "\n")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "work", "--kind", "anthropic", "--model", "claude", "--secret-file", key}, `POST /v1/agent-providers {"kind":"anthropic","model":"claude","name":"work","secret":"sk-key"}`},
		{[]string{"add", "mac", "--kind", "openai_compatible", "--model", "q", "--base-url", "http://localhost:1/v1"}, `POST /v1/agent-providers {"base_url":"http://localhost:1/v1","kind":"openai_compatible","model":"q","name":"mac"}`},
		{[]string{"add", "gw", "--kind", "anthropic", "--model", "m", "--base-url", "https://gw", "--auth", "bearer"}, `POST /v1/agent-providers {"auth":"bearer","base_url":"https://gw","kind":"anthropic","model":"m","name":"gw"}`},
		{[]string{"update", "work", "--model", "m2"}, `PATCH /v1/agent-providers/prv_1 {"model":"m2"}`},
		{[]string{"update", "prv_1", "--no-secret", "--no-ca-cert", "--name", "n"}, `PATCH /v1/agent-providers/prv_1 {"ca_cert":"","name":"n","secret":""}`},
		{[]string{"set-default", "work"}, `PUT /v1/agent-providers/default {"id":"prv_1"}`},
		{[]string{"delete", "work"}, `DELETE /v1/agent-providers/prv_1 `},
	} {
		out, errOut, err := runCLI(t, srv.URL, tok, append([]string{"providers"}, tc.args...)...)
		if err != nil || last != tc.want {
			t.Errorf("%v: request %q, want %q (err %v)", tc.args, last, tc.want, err)
		}
		if strings.Contains(out+errOut, "sk-key") {
			t.Errorf("%v prints the key", tc.args)
		}
	}
	last = ""
	for _, args := range [][]string{
		{"add", "x", "--model", "m"},
		{"add", "x", "--kind", "anthropic", "--secret-file", empty},
		{"update", "work"},
		{"update", "work", "--no-secret", "--secret-file", key},
		{"update", "other", "--model", "m"},
	} {
		if _, _, err := runCLI(t, srv.URL, tok, append([]string{"providers"}, args...)...); err == nil || last != "" {
			t.Errorf("%v: err = %v, request = %q", args, err, last)
		}
	}
	out, _, err := runCLI(t, srv.URL, tok, "providers", "list")
	if err != nil || !strings.Contains(out, "prv_1") || !strings.Contains(out, "key_rejected  2026-12-16T01:02:03Z") {
		t.Errorf("list = %q, %v", out, err)
	}
}

func TestCLI_ProvidersTest(t *testing.T) {
	var last, result string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": "prv_1", "name": "work"}})
			return
		}
		body, _ := io.ReadAll(r.Body)
		last = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(string(body))
		_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "model": "claude", "tested_at": "2026-12-16T01:02:03Z", "duration_ms": 2140})
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for res, hint := range providerTestHints {
		result = res
		out, _, err := runCLI(t, srv.URL, tok, "providers", "test", "work")
		if want := res + " (model claude, 2.1s)\n" + hint + "\n"; out != want || (err == nil) != (res == "ok") {
			t.Errorf("output = %q, want %q (err %v)", out, want, err)
		}
		if last != "POST /v1/agent-providers/prv_1/test {}" {
			t.Errorf("request = %q", last)
		}
	}
	result = "timeout"
	out, _, err := runCLI(t, srv.URL, tok, "providers", "test", "prv_1", "--model", "m2", "--json")
	var got map[string]any
	if json.Unmarshal([]byte(out), &got) != nil || got["result"] != "timeout" || err == nil || last != `POST /v1/agent-providers/prv_1/test {"model":"m2"}` {
		t.Errorf("--json = %q, %v; request %q", out, err, last)
	}
	if _, _, err := runCLI(t, srv.URL, tok, "providers", "test", "gone"); err == nil {
		t.Error("an unknown provider was accepted")
	}
	if providerTestTimeout <= 100*time.Second {
		t.Errorf("the client gives up after %s", providerTestTimeout)
	}
}

func TestCLI_SignInProviders(t *testing.T) {
	var last string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := map[string]any{"id": "prv_1", "name": "claude", "kind": "claude", "model": "opus", "status": "sign_in_required",
			"volume_name": "workfort-signin-prv_1", "status_changed_at": "2026-12-16T01:02:03Z"}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode([]any{p})
			return
		}
		body, _ := io.ReadAll(r.Body)
		last = r.Method + " " + r.URL.Path + " " + strings.TrimSpace(string(body))
		if strings.HasSuffix(r.URL.Path, "/signed-in") {
			p["status"] = "ready"
		}
		_ = json.NewEncoder(w).Encode(p)
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_x"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, err := runCLI(t, srv.URL, tok, "providers", "add", "claude", "--kind", "claude", "--model", "opus")
	if err != nil || last != `POST /v1/agent-providers {"kind":"claude","model":"opus","name":"claude"}` ||
		!strings.Contains(out, "workfort-signin-prv_1") || !strings.Contains(out, "flow providers signed-in claude") {
		t.Errorf("add: %q, request %q, %v", out, last, err)
	}
	out, _, err = runCLI(t, srv.URL, tok, "providers", "signed-in", "claude")
	if err != nil || last != "POST /v1/agent-providers/prv_1/signed-in " || !strings.Contains(out, "Signed in claude (prv_1)") || strings.Contains(out, "sign_in_required") {
		t.Errorf("signed-in: %q, request %q, %v", out, last, err)
	}
	out, _, err = runCLI(t, srv.URL, tok, "providers", "list")
	if err != nil || !strings.Contains(out, "VOLUME") || !strings.Contains(out, "workfort-signin-prv_1") {
		t.Errorf("list = %q, %v", out, err)
	}
	if _, _, err := runCLI(t, srv.URL, tok, "providers", "signed-in", "other"); err == nil {
		t.Error("signed-in of an unknown provider succeeded")
	}
}
