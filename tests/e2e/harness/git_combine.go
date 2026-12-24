// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"fmt"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// GitRepo is a real bare repository that Combine's Git endpoint and compare
// API serve. Its branches carry empty commits, except those of CommitFiles.
type GitRepo struct {
	name string
	dir  string
	root string
	tree string

	// CompareDown makes the compare API fail; the Git endpoint still works.
	CompareDown atomic.Bool
}

// NewGitRepo creates repository name with a master branch of one commit.
func NewGitRepo(t testing.TB, name string) *GitRepo {
	t.Helper()
	root := t.TempDir()
	r := &GitRepo{name: name, root: root, dir: filepath.Join(root, filepath.FromSlash(name)+".git")}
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

// CommitFiles points branch at a new commit on parent that holds exactly files,
// path to content, and returns it.
func (r *GitRepo) CommitFiles(t testing.TB, branch, parent string, files map[string]string) string {
	t.Helper()
	var stream strings.Builder
	fmt.Fprintf(&stream, "commit refs/heads/%s\ncommitter e2e <e2e@example.com> 1700000000 +0000\ndata 5\nfiles\nfrom %s\ndeleteall\n",
		branch, r.git(t, "rev-parse", parent))
	for name, content := range files {
		fmt.Fprintf(&stream, "M 100644 inline %s\ndata %d\n%s\n", name, len(content), content)
	}
	cmd := exec.Command("git", "-C", r.dir, "fast-import", "--quiet", "--force")
	cmd.Env = append(os.Environ(), gitEnv...)
	cmd.Stdin = strings.NewReader(stream.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fast-import: %v: %s", err, out)
	}
	return r.git(t, "rev-parse", "refs/heads/"+branch)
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

// Handler serves the repository at /<name>.git, and Combine's compare API.
func (r *GitRepo) Handler(t testing.TB) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/", &cgi.Handler{
		Path: filepath.Join(r.git(t, "--exec-path"), "git-http-backend"),
		Env:  append([]string{"GIT_PROJECT_ROOT=" + r.root, "GIT_HTTP_EXPORT_ALL=1"}, gitEnv...),
	})
	mux.HandleFunc("GET /api/v1/repos/"+r.name+"/compare", r.compare)
	return mux
}

// compare answers like Combine's GET .../compare, without the commits.
func (r *GitRepo) compare(w http.ResponseWriter, req *http.Request) {
	if r.CompareDown.Load() {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "compare is down"})
		return
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
		cmd.Env = append(os.Environ(), gitEnv...)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	base, err := run("rev-parse", "--verify", req.URL.Query().Get("base")+"^{commit}")
	head, herr := run("rev-parse", "--verify", req.URL.Query().Get("head")+"^{commit}")
	if err != nil || herr != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": "ref_not_found", "error": "ref not found"})
		return
	}
	from, err := run("merge-base", base, head)
	names, nerr := run("diff", "--name-status", "-M", from, head)
	if err != nil || nerr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "diff failed"})
		return
	}
	files := []map[string]any{}
	for line := range strings.Lines(names) {
		cols := strings.Split(strings.TrimSpace(line), "\t")
		f := map[string]any{"path": cols[len(cols)-1]}
		switch cols[0][0] {
		case 'A':
			f["status"] = "added"
		case 'D':
			f["status"] = "deleted"
		case 'R':
			f["status"], f["old_path"] = "renamed", cols[1]
		default:
			f["status"] = "modified"
		}
		patch, _ := run(append([]string{"diff", "-U0", "-M", from, head, "--"}, cols[1:]...)...)
		lines := []map[string]any{}
		for l := range strings.Lines(patch) {
			l = strings.TrimSuffix(l, "\n")
			if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") {
				lines = append(lines, map[string]any{"type": "add", "content": l[1:]})
			} else if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") {
				lines = append(lines, map[string]any{"type": "del", "content": l[1:]})
			}
		}
		if len(lines) > 0 {
			f["hunks"] = []map[string]any{{"lines": lines}}
		}
		files = append(files, f)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"base_sha": base, "head_sha": head, "merge_base_sha": from, "mode": "three_dot",
		"diff": map[string]any{"total_files": len(files), "truncated": false, "files": files},
	})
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
