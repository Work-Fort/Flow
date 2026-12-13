// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func writeTok(t *testing.T, dir, name, tok string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseOrgTokenFiles(t *testing.T) {
	got, err := ParseOrgTokenFiles([]string{
		"Work-Fort=/run/secrets/wf",
		"Kazatronics=/run/secrets/kz, KazW=/run/secrets/kw",
		"",
		"VoidableUI = /run/secrets/vu",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := map[string]string{
		"Work-Fort":   "/run/secrets/wf",
		"Kazatronics": "/run/secrets/kz",
		"KazW":        "/run/secrets/kw",
		"VoidableUI":  "/run/secrets/vu",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("owner %s: got %q want %q", k, got[k], v)
		}
	}

	for _, bad := range [][]string{
		{"no-equals"},
		{"=/path"},
		{"Owner="},
		{"Work-Fort=/a", "work-fort=/b"},
	} {
		if _, err := ParseOrgTokenFiles(bad); err == nil {
			t.Fatalf("expected error for %v", bad)
		}
	}
}

// TestAdapter_RoutesTokenByOwner verifies per-owner token selection
// (case-insensitive), default fallback for unlisted owners, per-request
// re-reading after rotation, and fail-closed behaviour when an owner's file
// disappears (never falling back to the default token).
func TestAdapter_RoutesTokenByOwner(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{} // owner -> Authorization
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
		mu.Lock()
		seen[parts[0]] = r.Header.Get("Authorization")
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 1, "title": "t", "state": "open",
			"head": map[string]any{"ref": "h", "sha": "s"}, "base": map[string]any{"ref": "main"},
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	def := writeTok(t, dir, "default", "ghp_default")
	wf := writeTok(t, dir, "wf", "ghp_workfort")
	kz := writeTok(t, dir, "kz", "ghp_kazatronics")
	kw := writeTok(t, dir, "kw", "ghp_kazw")
	vu := writeTok(t, dir, "vu", "ghp_voidable")

	ad, err := New(Config{
		APIBaseURL: srv.URL,
		TokenFile:  def,
		OrgTokenFiles: map[string]string{
			"Work-Fort": wf, "Kazatronics": kz, "KazW": kw, "VoidableUI": vu,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	get := func(repo string) error {
		_, err := ad.GetPullRequest(ctx, repo, 1)
		return err
	}

	for repo, want := range map[string]string{
		"Work-Fort/Flow":     "Bearer ghp_workfort",
		"kazatronics/infra":  "Bearer ghp_kazatronics",
		"KazW/dotfiles":      "Bearer ghp_kazw",
		"VoidableUI/ui":      "Bearer ghp_voidable",
		"someone-else/thing": "Bearer ghp_default",
	} {
		if err := get(repo); err != nil {
			t.Fatalf("%s: %v", repo, err)
		}
		owner := strings.Split(repo, "/")[0]
		mu.Lock()
		got := seen[owner]
		mu.Unlock()
		if got != want {
			t.Fatalf("%s: Authorization=%q want %q", repo, got, want)
		}
	}

	// Atomic rotation: write-new-then-rename, as secret-sync does.
	tmp := writeTok(t, dir, "wf.tmp", "ghp_workfort_rotated")
	if err := os.Rename(tmp, wf); err != nil {
		t.Fatal(err)
	}
	if err := get("Work-Fort/Flow"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if seen["Work-Fort"] != "Bearer ghp_workfort_rotated" {
		t.Fatalf("rotation not picked up: %q", seen["Work-Fort"])
	}
	mu.Unlock()

	// Missing per-owner file must fail closed, not use the default token.
	if err := os.Remove(kz); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	delete(seen, "Kazatronics")
	mu.Unlock()
	if err := get("Kazatronics/infra"); err == nil {
		t.Fatal("expected error when owner token file is missing")
	}
	mu.Lock()
	_, called := seen["Kazatronics"]
	mu.Unlock()
	if called {
		t.Fatal("request was sent despite missing owner token file")
	}
}

func TestNew_RejectsBlankOrgTokenEntry(t *testing.T) {
	if _, err := New(Config{OrgTokenFiles: map[string]string{"Work-Fort": " "}}); err == nil {
		t.Fatal("expected error for blank org token path")
	}
}
