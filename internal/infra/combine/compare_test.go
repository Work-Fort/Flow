// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// gitRepoServer serves a real repository, org/app.git, over Git smart HTTP.
func gitRepoServer(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "org", "app.git")
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "--bare")
	tree := git("hash-object", "-t", "tree", "-w", os.DevNull)
	root1 := git("commit-tree", tree, "-m", "root")
	master := git("commit-tree", tree, "-p", root1, "-m", "master moved on")
	git("update-ref", "refs/heads/master", master)
	git("update-ref", "refs/heads/same", master)
	git("update-ref", "refs/heads/behind", root1)
	git("update-ref", "refs/heads/ahead", git("commit-tree", tree, "-p", master, "-m", "work"))
	git("update-ref", "refs/heads/diverged", git("commit-tree", tree, "-p", root1, "-m", "other work"))
	git("update-ref", "refs/heads/unrelated", git("commit-tree", tree, "-m", "no shared history"))

	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestAdapter_CompareBranch(t *testing.T) {
	ctx := context.Background()
	ad, err := New(Config{BaseURL: gitRepoServer(t), Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		branch, base string
		want         domain.BranchComparison
	}{
		{"ahead", "master", domain.BranchComparison{BranchExists: true, BaseExists: true, HasNewCommits: true}},
		{"diverged", "master", domain.BranchComparison{BranchExists: true, BaseExists: true, HasNewCommits: true}},
		{"unrelated", "master", domain.BranchComparison{BranchExists: true, BaseExists: true, HasNewCommits: true}},
		{"same", "master", domain.BranchComparison{BranchExists: true, BaseExists: true}},
		{"behind", "master", domain.BranchComparison{BranchExists: true, BaseExists: true}},
		{"nope", "master", domain.BranchComparison{BaseExists: true}},
		{"ahead", "nope", domain.BranchComparison{BranchExists: true}},
	} {
		got, err := ad.CompareBranch(ctx, "org/app", tc.branch, tc.base)
		if err != nil {
			t.Errorf("%s vs %s: %v", tc.branch, tc.base, err)
			continue
		}
		tip, err := ad.BranchTip(ctx, "org/app", tc.branch)
		if got.Tip != tip || (tip == "") == tc.want.BranchExists || errors.Is(err, domain.ErrNotFound) == tc.want.BranchExists {
			t.Errorf("%s: compared tip %q, BranchTip = %q, %v", tc.branch, got.Tip, tip, err)
		}
		got.Tip = ""
		if *got != tc.want {
			t.Errorf("%s vs %s = %+v, want %+v", tc.branch, tc.base, *got, tc.want)
		}
	}
	if _, err := ad.CompareBranch(ctx, "org/nope", "ahead", "master"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing repo: err = %v, want ErrNotFound", err)
	}
	if _, err := ad.BranchTip(ctx, "org/nope", "ahead"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing repo: tip err = %v, want ErrNotFound", err)
	}
}

func TestAdapter_CompareBranchErrors(t *testing.T) {
	url := gitRepoServer(t)
	ad, _ := New(Config{BaseURL: url, Token: "wrong"})
	if _, err := ad.CompareBranch(context.Background(), "org/app", "ahead", "master"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("bad token: err = %v, want ErrPermissionDenied", err)
	}
	down, _ := New(Config{BaseURL: "http://127.0.0.1:1"})
	if _, err := down.CompareBranch(context.Background(), "org/app", "ahead", "master"); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("down: err = %v, want ErrRuntimeUnavailable", err)
	}

	// Replies that are cut short or are not Git must never read as "no commits"
	// or "no such branch".
	const refs = "001e# service=git-upload-pack\n0000" +
		"0032" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" + " HEAD\n"
	for _, body := range []string{"", "<html>login</html>", refs} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		ad, _ := New(Config{BaseURL: srv.URL})
		if res, err := ad.CompareBranch(context.Background(), "org/app", "ahead", "master"); err == nil {
			t.Errorf("body %q: got %+v, want an error", body, res)
		}
		srv.Close()
	}
}

// TestAdapter_HasCommitsBeyondReplies: only a complete shallow list proves
// that there are commits, and only an empty reply that there are none.
func TestAdapter_HasCommitsBeyondReplies(t *testing.T) {
	for _, tc := range []struct {
		name, body    string
		want, wantErr bool
	}{
		{"list", "000fshallow abc0000", true, false},
		{"empty list", "0000", true, false},
		{"empty", "", false, false},
		{"cut short", "000fshallow abc", false, true},
		{"error packet", "000bERR bad", false, true},
		{"not git", "<html></html>", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
			defer srv.Close()
			ad, _ := New(Config{BaseURL: srv.URL})
			got, err := ad.hasCommitsBeyond(context.Background(), "org/app", "abc", "master")
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("got %v, %v", got, err)
			}
		})
	}
}

func TestAdapter_BranchContains(t *testing.T) {
	ctx := context.Background()
	ad, err := New(Config{BaseURL: gitRepoServer(t), Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	tip := func(branch string) string {
		t.Helper()
		c, err := ad.BranchTip(ctx, "org/app", branch)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, tc := range []struct {
		branch, commit string
		want           bool
	}{
		{"ahead", tip("ahead"), true},
		{"ahead", tip("master"), true},
		{"ahead", tip("behind"), true},
		{"master", tip("ahead"), false},
		{"ahead", tip("diverged"), false},
		{"ahead", tip("unrelated"), false},
		{"ahead", strings.Repeat("ab", 20), false}, // Combine does not have it
	} {
		got, err := ad.BranchContains(ctx, "org/app", tc.branch, tc.commit)
		if err != nil || got != tc.want {
			t.Errorf("%s contains %.8s = %v, %v; want %v", tc.branch, tc.commit, got, err, tc.want)
		}
	}
	if _, err := ad.BranchContains(ctx, "org/app", "nope", tip("ahead")); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing branch: err = %v, want ErrNotFound", err)
	}
	if _, err := ad.BranchContains(ctx, "org/nope", "ahead", tip("ahead")); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing repo: err = %v, want ErrNotFound", err)
	}
}
