// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// folderNexus is a vmNexus whose share "workfort-auth" has the folders in
// signedIn: without a folder the VM is refused, and without a sign-in (false)
// the worker exits at once with code 77. With noSubpaths the share is set up
// without allow_subpaths.
type folderNexus struct {
	*vmNexus
	folderMu sync.Mutex
	signedIn map[string]bool
	shares   [][]string // of every VM asked for

	noSubpaths bool
}

func (n *folderNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if name, ok := strings.CutPrefix(r.URL.Path, "/v1/drives/alpha-"); ok && r.Method == http.MethodGet { // the repository's drives
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "id-alpha-" + name, "name": "alpha-" + name})
		return
	}
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/vms") {
		n.vmNexus.ServeHTTP(w, r)
		return
	}
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	if r.URL.Path != "/v1/vms" {
		n.vmNexus.ServeHTTP(w, r)
		if strings.HasSuffix(r.URL.Path, "/start") {
			account, _ := strings.CutPrefix(n.shares[len(n.shares)-1][0], "workfort-auth/")
			if !n.signedIn[account] {
				n.with(func() { n.exitCode, n.vms[strings.Split(r.URL.Path, "/")[3]] = 77, "stopped" })
			}
		}
		return
	}
	var b struct {
		Name   string
		Shares []string
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	n.shares = append(n.shares, b.Shares)
	for _, s := range b.Shares {
		account, ok := strings.CutPrefix(s, "workfort-auth/")
		detail := ""
		if _, exists := n.signedIn[account]; !ok {
			detail = fmt.Sprintf("unknown host share %q: not configured", s)
		} else if n.noSubpaths {
			detail = fmt.Sprintf(`host share "workfort-auth" does not allow subpaths, requested %q: set allow_subpaths`, s)
		} else if !exists {
			detail = fmt.Sprintf(`host share %q: directory "/srv/workfort/auth/%s" does not exist: create it on the host`, s, account)
		}
		if detail != "" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"title": "Bad Request", "status": http.StatusBadRequest, "detail": detail})
			return
		}
	}
	n.with(func() { n.vms[b.Name] = "created" })
	w.WriteHeader(http.StatusCreated)
	_, _ = fmt.Fprintf(w, `{"id":%q}`, b.Name)
}

func (n *folderNexus) asked() []string {
	n.folderMu.Lock()
	defer n.folderMu.Unlock()
	var out []string
	for _, s := range n.shares {
		out = append(out, strings.Join(s, "+"))
	}
	return out
}

// Accounts are folders of one parent share. Flow mounts only the chosen one,
// moves on from accounts without a sign-in, and waits when none is left.
func TestAuthParentShare(t *testing.T) {
	nexus := &folderNexus{vmNexus: &vmNexus{vms: map[string]string{}}, signedIn: map[string]bool{"empty": false}}
	nexusSrv := httptest.NewServer(nexus)
	t.Cleanup(nexusSrv.Close)
	hive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerRuntimeImage(w, r) {
			return
		}
		if r.URL.Path != "/v1/profiles/resolve-candidates" {
			http.Error(w, `{"detail":"not found"}`, http.StatusNotFound)
			return
		}
		var cands []string
		for _, ref := range []string{"../etc", "missing", "empty"} {
			cands = append(cands, fmt.Sprintf(`{"id":"%[1]s:m","credential_source":"auth_share","allot":{"account":%[1]q},"profile":{"runtime":"native","model":"m","credential_ref":%[1]q}}`, ref))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"strategy":"s","candidates":[%s]}`, strings.Join(cands, ","))
	}))
	t.Cleanup(hive.Close)

	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+nexusSrv.URL, "FLOW_NEXUS_ROUTING_SHARES="),
		harness.WithEnvExtraArgs("--hive-url", hive.URL, "--nexus-auth-parent-share", "workfort-auth",
			"--worker-liveness-interval", "100ms", "--worker-spawn-grace", "0s"))
	t.Cleanup(func() { env.Cleanup(t) })
	e := &resourceEnv{Env: env, c: harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))}
	project := e.post(t, "/v1/projects", map[string]any{"name": "alpha", "channel_name": "#alpha"})
	for _, resource := range []string{"share:workfort-auth/*", "drive:alpha-state", "drive:alpha-secrets"} {
		e.own(t, resource, "project:"+project)
	}

	inst := e.post(t, "/v1/instances", instanceBody(project, map[string]any{"notify_channel": "alpha"}))
	item := e.start(t, inst, "alpha")
	e.waitFor(t, item, "waiting_for_sign_in")
	if got := nexus.asked(); !slices.Equal(got, []string{"workfort-auth/missing", "workfort-auth/empty"}) {
		t.Fatalf("VMs asked for with %v", got)
	}
	notices := func() (out []string) {
		for _, m := range env.Sharkfin.Messages() {
			if strings.Contains(m.Body, item) {
				out = append(out, m.Body)
			}
		}
		return out
	}
	eventually(t, "a notice", func() bool { return len(notices()) > 0 })

	// The wait survives a restart of Flow, without another VM or notice.
	env.Daemon.Restart(t)
	e.waitFor(t, item, "waiting_for_sign_in")
	if got := notices(); len(got) != 1 || !strings.Contains(got[0], "`missing`, `empty` need a sign-in") || spawnFailures(t, e.c, inst) != 0 {
		t.Fatalf("notices = %q", got)
	}

	// Someone signs in and restarts the worker.
	nexus.folderMu.Lock()
	nexus.signedIn["missing"] = true
	nexus.folderMu.Unlock()
	if status, body, err := e.c.PostJSON("/v1/items/"+item+"/worker/restart", nil, nil); err != nil || status/100 != 2 {
		t.Fatalf("restart: status=%d body=%s err=%v", status, body, err)
	}
	e.waitFor(t, item, "running")
	if got := nexus.asked(); len(got) != 3 || got[2] != "workfort-auth/missing" {
		t.Errorf("VMs asked for with %v", got)
	}

	// A share that is set up wrongly is an ordinary start error with Nexus's
	// reason: no other account is tried, and nobody is asked to sign in.
	nexus.folderMu.Lock()
	nexus.noSubpaths = true
	nexus.folderMu.Unlock()
	item = e.start(t, inst, "alpha")
	if got := e.waitFor(t, item, "spawn_failed"); !strings.Contains(got.Error, "does not allow subpaths") {
		t.Errorf("last_spawn_error = %q", got.Error)
	}
	if got := nexus.asked(); len(got) != 4 || spawnFailures(t, e.c, inst) != 1 {
		t.Errorf("VMs asked for with %v", got)
	}
	eventually(t, "a failure notice", func() bool { return len(notices()) > 0 })
	if got := notices(); len(got) != 1 || !strings.Contains(got[0], "does not allow subpaths") || strings.Contains(got[0], "sign-in") {
		t.Errorf("notices = %q", got)
	}
}
