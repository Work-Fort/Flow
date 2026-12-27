// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

const testPrincipal = "local-worker-wi-be027755"

func TestWorkerPrincipal(t *testing.T) {
	if got := workerPrincipal(testItem); got != testPrincipal {
		t.Errorf("principal = %s", got)
	}
}

func TestMintersRefuseEmptyScopes(t *testing.T) {
	for _, scopes := range [][]string{nil, {}, {" ", ""}} {
		if _, err := NewFlowKeyMinter(nil, scopes); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("flow %q: %v", scopes, err)
		}
		if _, err := NewHTTPKeyMinter(HTTPKeyMinterConfig{Service: "hive", BaseURL: "http://hive", AdminKey: "k", Scopes: scopes}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("http %q: %v", scopes, err)
		}
	}
}

func TestHTTPKeyMinterConfigValidation(t *testing.T) {
	for _, cfg := range []HTTPKeyMinterConfig{
		{Service: "hive", AdminKey: "k", Scopes: []string{"s"}},
		{Service: "hive", BaseURL: "/api", AdminKey: "k", Scopes: []string{"s"}},
		{Service: "hive", BaseURL: "http://hive", Scopes: []string{"s"}},
	} {
		if _, err := NewHTTPKeyMinter(cfg); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
}

func TestFlowKeyMinter(t *testing.T) {
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	m, err := NewFlowKeyMinter(store, []string{"agent-operations"})
	if err != nil {
		t.Fatal(err)
	}
	key, err := m.Mint(ctx, testPrincipal, runtimeACP)
	if err != nil {
		t.Fatal(err)
	}
	other, err := m.Mint(ctx, "local-worker-wi-other", runtimeACP)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := store.GetAPIKeyByHash(ctx, flowauth.HashKey(key))
	if err != nil || rec.Name != testPrincipal || rec.Principal != testPrincipal || !slices.Equal(rec.Groups, []string{"agent-operations"}) {
		t.Fatalf("stored key = %+v, %v", rec, err)
	}

	if rec.Agent {
		t.Error("a worker's key passes as an agent's")
	}
	agentKey, err := m.Mint(ctx, "agt-1", runtimeACP)
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := store.GetAPIKeyByHash(ctx, flowauth.HashKey(agentKey)); err != nil || !rec.Agent {
		t.Errorf("an agent's key = %+v, %v", rec, err)
	}

	// A new minter, as after a restart, finds the key by its principal.
	m, _ = NewFlowKeyMinter(store, []string{"agent-operations"})
	for range 2 {
		if err := m.Revoke(ctx, testPrincipal); err != nil {
			t.Fatal(err)
		}
	}
	if rec, _ = store.GetAPIKeyByHash(ctx, flowauth.HashKey(key)); rec.RevokedAt == nil {
		t.Error("key not revoked")
	}
	if rec, _ = store.GetAPIKeyByHash(ctx, flowauth.HashKey(other)); rec.RevokedAt != nil {
		t.Error("another worker's key was revoked")
	}
}

func TestHTTPKeyMinter(t *testing.T) {
	var posted map[string]any
	var deleted []string
	status := map[string]int{"a": 204, "b": 404}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/api-keys", func(w http.ResponseWriter, r *http.Request) {
		posted = nil
		_ = json.NewDecoder(r.Body).Decode(&posted)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"a","key":"sfk_new"}`))
	})
	mux.HandleFunc("GET /api/v1/api-keys", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("principal") != testPrincipal {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`[
			{"id":"a","principal":"` + testPrincipal + `"},
			{"id":"b","principal":"` + testPrincipal + `","revoked_at":null},
			{"id":"old","principal":"` + testPrincipal + `","revoked_at":"2026-12-01T00:00:00Z"},
			{"id":"admin","principal":"admin"}]`))
	})
	mux.HandleFunc("DELETE /api/v1/api-keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		deleted = append(deleted, r.PathValue("id"))
		w.WriteHeader(status[r.PathValue("id")])
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rotated" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	keyFile := filepath.Join(t.TempDir(), "admin")
	write := func(s string) {
		if err := os.WriteFile(keyFile, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("stale\n")
	m, err := NewHTTPKeyMinter(HTTPKeyMinterConfig{Service: "sharkfin", BaseURL: srv.URL + "/api/", AdminKeyFile: keyFile, Scopes: []string{"agent-build"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Mint(t.Context(), testPrincipal, runtimeACP); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("unauthorized mint: %v", err)
	}
	write("rotated\n")
	key, err := m.Mint(t.Context(), testPrincipal, runtimeACP)
	if err != nil || key != "sfk_new" {
		t.Fatalf("mint = %q, %v", key, err)
	}
	if posted["name"] != testPrincipal || posted["principal"] != testPrincipal || len(posted["scopes"].([]any)) != 1 {
		t.Errorf("posted %v", posted)
	}

	if _, sent := posted["runtime"]; sent {
		t.Error("the runtime was sent to a service that does not know it")
	}
	m.cfg.SendRuntime = true
	for _, rt := range []string{runtimeACP, runtimeNative} {
		if _, err := m.Mint(t.Context(), testPrincipal, rt); err != nil || posted["runtime"] != rt {
			t.Errorf("runtime %s: posted %v, %v", rt, posted, err)
		}
	}

	if err := m.Revoke(t.Context(), testPrincipal); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{"a", "b"}) {
		t.Errorf("deleted %v", deleted)
	}
	status["a"] = 500
	if err := m.Revoke(t.Context(), testPrincipal); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("failed revoke: %v", err)
	}
}
