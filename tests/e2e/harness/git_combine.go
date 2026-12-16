// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// GitRepo is a real bare repository that Combine's Git endpoint serves. Its
// branches carry empty commits.
type GitRepo struct {
	dir  string
	root string
	tree string
}

// NewGitRepo creates repository name with a master branch of one commit.
func NewGitRepo(t testing.TB, name string) *GitRepo {
	t.Helper()
	root := t.TempDir()
	r := &GitRepo{root: root, dir: filepath.Join(root, filepath.FromSlash(name)+".git")}
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.git(t, "init", "-q", "--bare")
	r.tree = r.git(t, "hash-object", "-t", "tree", "-w", os.DevNull)
	r.git(t, "update-ref", "refs/heads/master", r.git(t, "commit-tree", r.tree, "-m", "root"))
	return r
}

// Commit points branch at a new commit on parent and returns it. A parent other
// than the branch's tip makes it a force-push.
func (r *GitRepo) Commit(t testing.TB, branch, parent, subject string) string {
	t.Helper()
	tip := r.git(t, "commit-tree", r.tree, "-p", parent, "-m", subject)
	r.git(t, "update-ref", "refs/heads/"+branch, tip)
	return tip
}

// Branch points branch at master, plus one commit of its own if withCommit.
func (r *GitRepo) Branch(t testing.TB, branch string, withCommit bool) {
	t.Helper()
	tip := r.git(t, "rev-parse", "refs/heads/master")
	if withCommit {
		tip = r.git(t, "commit-tree", r.tree, "-p", tip, "-m", "work on "+branch)
	}
	r.git(t, "update-ref", "refs/heads/"+branch, tip)
}

// Handler serves the repository at /<name>.git.
func (r *GitRepo) Handler(t testing.TB) http.Handler {
	t.Helper()
	return &cgi.Handler{
		Path: filepath.Join(r.git(t, "--exec-path"), "git-http-backend"),
		Env:  append([]string{"GIT_PROJECT_ROOT=" + r.root, "GIT_HTTP_EXPORT_ALL=1"}, gitEnv...),
	}
}

var gitEnv = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}

func (r *GitRepo) git(t testing.TB, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=e2e", "-c", "user.email=e2e@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), gitEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
