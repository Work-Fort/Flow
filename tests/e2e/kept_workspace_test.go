// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// keepNexus is a statefulNexus whose workers can exit, and which can be full or
// down.
type keepNexus struct {
	*statefulNexus
	exitCode   int
	full, down bool
	cloned     []string            // sources
	mounted    map[string][]string // accounts of the VMs created, by VM name
}

func newKeepNexus() *keepNexus {
	return &keepNexus{statefulNexus: newStatefulNexus(""), mounted: map[string][]string{}}
}

func (n *keepNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	down, full, code := n.down, n.full, n.exitCode
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	state, hasVM := n.vms[vmName(name)]
	hasDrive := n.drives[name]
	if r.Method == http.MethodPost && (r.URL.Path == "/v1/drives/clone" || r.URL.Path == "/v1/vms") && !down {
		body, _ := io.ReadAll(r.Body)
		var b struct {
			Source string `json:"source_volume_ref"`
			Name   string
			Shares []string
		}
		_ = json.Unmarshal(body, &b)
		if b.Source != "" {
			n.cloned = append(n.cloned, b.Source)
		} else if !full {
			for _, s := range b.Shares {
				n.mounted[b.Name] = append(n.mounted[b.Name], strings.TrimPrefix(s, "workfort-auth/"))
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	n.mu.Unlock()
	switch {
	case down:
		panic(http.ErrAbortHandler) // drops the connection
	case full && r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"status":503,"code":"insufficient_capacity"}`)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/drives/") && hasDrive:
		_, _ = fmt.Fprintf(w, `{"id":%[1]q,"name":%[1]q}`, name)
	case r.Method == http.MethodGet && hasVM && state == "stopped":
		_, _ = fmt.Fprintf(w, `{"id":"id-%[1]s","name":%[1]q,"state":"stopped","last_exit_code":%[2]d}`, vmName(name), code)
	default:
		n.statefulNexus.ServeHTTP(w, r)
	}
}

func (n *keepNexus) set(f func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f()
}

// exit ends the node's workers.
func (n *keepNexus) exit(code int, then func()) {
	n.set(func() {
		n.exitCode = code
		for name := range n.vms {
			n.vms[name] = "stopped"
		}
		then()
	})
}

func (n *keepNexus) driveNames() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for d, ok := range n.drives {
		if ok {
			out = append(out, d[:4])
		}
	}
	slices.Sort(out)
	return out
}

func (n *keepNexus) clones(source string) (count int) {
	n.set(func() {
		for _, c := range n.cloned {
			if c == source {
				count++
			}
		}
	})
	return count
}

// A worker whose account is out of quota, or not signed in, goes on with another
// account in the same work drive, on the node that has it.
func TestKeptWorkspace(t *testing.T) {
	a, b := newKeepNexus(), newKeepNexus()
	var urls []string
	for _, n := range []*keepNexus{a, b} {
		srv := httptest.NewServer(n)
		t.Cleanup(srv.Close)
		urls = append(urls, srv.URL)
	}
	var names atomic.Value // the accounts that Hive allows
	names.Store([]string{"one", "two", "three", "four"})
	hive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerRuntimeImage(w, r) {
			return
		}
		if r.URL.Path != "/v1/profiles/resolve-candidates" {
			http.Error(w, `{"detail":"not found"}`, http.StatusNotFound)
			return
		}
		var cands []string
		for _, ref := range names.Load().([]string) {
			cands = append(cands, fmt.Sprintf(`{"id":"%[1]s:m","credential_source":"auth_share","allot":{"account":%[1]q},"profile":{"runtime":"native","model":"m","credential_ref":%[1]q}}`, ref))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"strategy":"s","candidates":[%s]}`, strings.Join(cands, ","))
	}))
	t.Cleanup(hive.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+strings.Join(urls, ",")),
		harness.WithEnvExtraArgs("--hive-url", hive.URL, "--nexus-auth-parent-share", "workfort-auth", "--combine-url", combine.URL,
			"--worker-liveness-interval", "100ms", "--worker-spawn-grace", "0s", "--nexus-teardown-reconcile-interval", "100ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	e := &resourceEnv{Env: env, c: harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))}
	project := e.post(t, "/v1/projects", map[string]any{"name": "alpha", "channel_name": "#alpha"})
	inst := e.post(t, "/v1/instances", instanceBody(project, map[string]any{"keep_resources_in_scope": false, "notify_channel": "alpha", "master_drive": "m", "secrets_drive": "s"}))
	start := func() string {
		item := e.post(t, "/v1/instances/"+inst+"/items", map[string]any{
			"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"}})
		moveItem(t, e.c, item, "trn_df_start")
		e.waitFor(t, item, "running")
		return item
	}
	spawned := func(item string) (accounts []string) {
		vm := "worker-" + strings.ReplaceAll(item, "_", "-")
		for _, n := range []*keepNexus{a, b} {
			n.set(func() { accounts = append(accounts, n.mounted[vm]...) })
		}
		return accounts
	}
	wantSpawned := func(item string, want ...string) {
		t.Helper()
		eventually(t, fmt.Sprintf("workers on %v", want), func() bool { return slices.Equal(spawned(item), want) })
		e.waitFor(t, item, "running")
	}
	notices := func(item, text string) (count int) {
		for _, m := range env.Sharkfin.Messages() {
			if strings.Contains(m.Body, item) && strings.Contains(m.Body, text) {
				count++
			}
		}
		return count
	}
	nothing := func() {
		t.Helper()
		if vms, drives, _ := b.snapshot(); len(vms) != 0 || drives != 0 || b.clones("m") != 0 {
			t.Fatalf("the other node was used: vms %v, %d drives", vms, drives)
		}
	}

	item := start()
	b.set(func() { b.down = true }) // must not matter
	a.exit(80, func() {})
	wantSpawned(item, "one", "two")
	b.set(func() { b.down = false })
	a.exit(77, func() {})
	wantSpawned(item, "one", "two", "three")
	if a.clones("m") != 1 || a.clones("id-s") != 3 {
		t.Fatalf("clones of the master: %d, of the secrets: %d; want 1 and 3", a.clones("m"), a.clones("id-s"))
	}

	// The node fills up, and then does not answer: the start waits for it, also
	// after a restart of Flow.
	a.exit(80, func() { a.full = true })
	e.waitFor(t, item, "waiting_for_slot")
	eventually(t, "only the work drive left", func() bool { return slices.Equal(a.driveNames(), []string{"wrk-"}) })
	nothing()
	// Flow posts the notice after it has stored the wait; a restart in between
	// would lose it.
	eventually(t, "the waiting notice", func() bool { return notices(item, "has its workspace") == 1 })
	a.set(func() { a.full, a.down = false, true })
	env.Daemon.Restart(t)
	e.waitFor(t, item, "waiting_for_slot")
	nothing()
	a.set(func() { a.down = false })
	env.Daemon.Restart(t)
	wantSpawned(item, "one", "two", "three", "four")
	if a.clones("m") != 1 || notices(item, "has its workspace") != 1 {
		t.Errorf("clones of the master: %d; waiting notices: %d", a.clones("m"), notices(item, "has its workspace"))
	}
	nothing()

	// The item leaves the step: nothing is kept any more.
	moveItem(t, e.c, item, "trn_df_review")
	eventually(t, "the drives removed", func() bool { return len(a.driveNames()) == 0 })

	// So it is when the item leaves while its drive waits, with a restart of Flow
	// in between. Its worker starts on an account whose quota nobody used up.
	item = start()
	wantSpawned(item, "two")
	a.exit(80, func() { a.full = true })
	e.waitFor(t, item, "waiting_for_slot")
	env.Daemon.Restart(t)
	moveItem(t, e.c, item, "trn_df_review")
	eventually(t, "the kept drive removed", func() bool { return len(a.driveNames()) == 0 })

	// A drive that is gone means a fresh start on any node, and a notice.
	a.set(func() { a.full = false })
	names.Store([]string{"five", "six"})
	item = start()
	a.exit(80, func() { a.full = true })
	e.waitFor(t, item, "waiting_for_slot")
	a.set(func() { clear(a.drives) })
	env.Daemon.Restart(t)
	wantSpawned(item, "five", "six")
	eventually(t, "a notice about the lost work", func() bool { return notices(item, "had not pushed is lost") == 1 })
	if vms, _, _ := b.snapshot(); len(vms) != 1 || b.clones("m") != 1 || spawnFailures(t, e.c, inst) != 0 {
		t.Errorf("on the other node: vms %v, %d clones", vms, b.clones("m"))
	}
}
