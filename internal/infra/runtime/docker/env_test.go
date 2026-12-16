// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"maps"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// spawnEnv starts a worker and returns its environment and secret files.
func spawnEnv(t *testing.T, services []string, spec domain.WorkerSpec) (env map[string]string, files []string) {
	t.Helper()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	level := log.GetLevel()
	log.SetLevel(log.DebugLevel)
	defer func() { log.SetOutput(os.Stderr); log.SetLevel(level) }()

	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, func(c *Config) {
		for _, s := range services {
			c.Minters = append(c.Minters, newFakeMinter(s))
		}
	})
	if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	c := f.containers[testContainer]
	// The fake keys are "secret-<service>-<n>".
	if strings.Contains(c.raw, "secret-") || strings.Contains(logs.String(), "secret-") {
		t.Errorf("a key is in the container settings or logs:\n%s\n%s", c.raw, &logs)
	}
	env = map[string]string{}
	for _, kv := range c.body.Env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := env[k]; dup {
			t.Errorf("%s is set twice", k)
		}
		env[k] = v
	}
	for tr := tar.NewReader(bytes.NewReader(c.archive)); ; {
		h, err := tr.Next()
		if err != nil {
			return env, files
		}
		if h.Typeflag == tar.TypeReg {
			files = append(files, "/"+h.Name)
		}
	}
}

func TestWorkerKeyVariablesMatchFiles(t *testing.T) {
	for _, services := range [][]string{{"flow"}, {"flow", "hive"}, {"flow", "sharkfin", "hive", "combine"}} {
		env, files := spawnEnv(t, services, testSpec())
		var paths []string
		for k, v := range env {
			if strings.HasSuffix(k, "_TOKEN_FILE") {
				paths = append(paths, v)
				if want := strings.ToLower(strings.TrimSuffix(k, "_TOKEN_FILE")); filepath.Base(v) != want {
					t.Errorf("%s = %s", k, v)
				}
			}
		}
		slices.Sort(paths)
		slices.Sort(files)
		if len(paths) != len(services) || !slices.Equal(paths, files) {
			t.Errorf("services %v: variables name %v, delivered %v", services, paths, files)
		}
	}
}

func TestWorkerEnvConnections(t *testing.T) {
	all := []string{"flow", "sharkfin", "hive", "combine"}
	spec := func(extra map[string]string) domain.WorkerSpec {
		s := testSpec()
		maps.Copy(s.Env, map[string]string{"SHARKFIN_URL": "http://sharkfin:16000", "COMBINE_URL": "http://combine:23235"})
		maps.Copy(s.Env, extra)
		return s
	}
	gitVars := func(env map[string]string) (n int) {
		for k := range env {
			if strings.HasPrefix(k, "GIT_") {
				n++
			}
		}
		return n
	}

	env, _ := spawnEnv(t, all, spec(nil))
	if env["SHARKFIN_DAEMON"] != "http://sharkfin:16000" {
		t.Errorf("SHARKFIN_DAEMON = %q", env["SHARKFIN_DAEMON"])
	}
	if env["GIT_CONFIG_COUNT"] != "2" || gitVars(env) != 5 || env["GIT_CONFIG_KEY_1"] != "credential.http://combine:23235.helper" {
		t.Errorf("git settings = %v", env)
	}

	// What the spec sets wins, and the derived settings follow it.
	env, _ = spawnEnv(t, all, spec(map[string]string{
		"HIVE_TOKEN_FILE": "/own", "SHARKFIN_URL": "http://other", "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "user.name", "GIT_CONFIG_VALUE_0": "me",
	}))
	if env["HIVE_TOKEN_FILE"] != "/own" || env["SHARKFIN_DAEMON"] != "http://other" {
		t.Errorf("overridden env = %v", env)
	}
	if env["GIT_CONFIG_COUNT"] != "1" || env["GIT_CONFIG_KEY_0"] != "user.name" || gitVars(env) != 3 {
		t.Errorf("git settings were mixed: %v", env)
	}
	if env, _ = spawnEnv(t, all, spec(map[string]string{"SHARKFIN_DAEMON": "http://own"})); env["SHARKFIN_DAEMON"] != "http://own" {
		t.Errorf("SHARKFIN_DAEMON = %q", env["SHARKFIN_DAEMON"])
	}

	// Without a Combine key or a usable address, git is left alone.
	if env, _ = spawnEnv(t, []string{"flow"}, spec(nil)); gitVars(env) != 0 {
		t.Errorf("git settings without a key: %v", env)
	}
	if env, _ = spawnEnv(t, all, testSpec()); gitVars(env) != 0 || env["SHARKFIN_DAEMON"] != "" {
		t.Errorf("settings without addresses: %v", env)
	}
}

// gitServer serves root's repositories to anyone who signs in with key, and
// records the passwords it was sent.
type gitServer struct {
	*httptest.Server
	mu        sync.Mutex
	requests  int
	passwords []string
}

func newGitServer(t *testing.T, root, key string) *gitServer {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(out)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"},
	}
	s := &gitServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, ok := r.BasicAuth()
		s.mu.Lock()
		s.requests++
		if ok {
			s.passwords = append(s.passwords, password)
		}
		s.mu.Unlock()
		if !ok || password != key {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestGitUsesCombineKey(t *testing.T) {
	const key = "cmb_worker%s'key" // must reach Combine as it is
	home, root := t.TempDir(), t.TempDir()
	keyFile := filepath.Join(home, "key")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(keyFile, key)
	// An image's own helper must neither answer first nor be given the key.
	store := filepath.Join(home, "stored")
	write(filepath.Join(home, ".gitconfig"), "[credential]\n\thelper = store --file="+store+"\n[user]\n\tname = t\n\temail = t@example.com\n")

	combine, other := newGitServer(t, root, key), newGitServer(t, root, "never")
	write(store, strings.Replace(combine.URL, "://", "://image:wrong@", 1)+"\n")

	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	for k, v := range gitCredentialEnv(combine.URL+"/", keyFile) {
		if strings.Contains(v, key) {
			t.Errorf("%s reveals the key", k)
		}
		env = append(env, k+"="+v)
	}
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if strings.Contains(string(out), key) {
			t.Errorf("git %v prints the key", args)
		}
		if err != nil {
			t.Logf("git %v: %v: %s", args, err, out)
		}
		return err
	}
	must := func(args ...string) {
		t.Helper()
		if err := git(args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	bare, clone := filepath.Join(root, "app.git"), filepath.Join(home, "clone")
	must("init", "-q", "--bare", bare)
	must("-C", bare, "config", "http.receivepack", "true")

	must("clone", "-q", combine.URL+"/app.git", clone)
	must("-C", clone, "commit", "-q", "--allow-empty", "-m", "work")
	must("-C", clone, "push", "-q", "origin", "HEAD:refs/heads/feat/x")
	must("-C", bare, "rev-parse", "--verify", "refs/heads/feat/x")
	if len(combine.passwords) == 0 || slices.ContainsFunc(combine.passwords, func(p string) bool { return p != key }) {
		t.Errorf("Combine was sent %q", combine.passwords)
	}
	if data, err := os.ReadFile(store); err != nil || strings.Contains(string(data), "cmb_") {
		t.Errorf("the image's helper was given the key (%v)", err)
	}

	if err := git("ls-remote", other.URL+"/app.git"); err == nil {
		t.Error("the other server accepted git")
	}
	if other.requests == 0 || len(other.passwords) != 0 {
		t.Errorf("the other server got %d requests and the passwords %q", other.requests, other.passwords)
	}

	// The file is read each time, so a new key is used at once.
	write(keyFile, "outdated")
	if err := git("ls-remote", combine.URL+"/app.git"); err == nil || !slices.Contains(combine.passwords, "outdated") {
		t.Errorf("with another key in the file: %v, sent %q", err, combine.passwords)
	}
}
