// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// driveNexus is a fake Nexus whose drives exist by name and as "id-<name>". It
// records clones and can be at its VM limit.
type driveNexus struct {
	mu     sync.Mutex
	full   bool
	down   bool // drive lookups fail
	asked  int  // VMs asked for
	cloned []string
	shares [][]string
}

func (n *driveNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(v)
	}
	ref, isDrive := strings.CutPrefix(r.URL.Path, "/v1/drives/")
	switch {
	case r.Method == http.MethodGet && isDrive && n.down:
		http.Error(w, "database is locked", http.StatusInternalServerError)
	case r.Method == http.MethodGet && isDrive:
		name := strings.TrimPrefix(ref, "id-")
		reply(map[string]string{"id": "id-" + name, "name": name})
	case r.Method == http.MethodGet, r.Method == http.MethodDelete:
		http.Error(w, "not found", http.StatusNotFound)
	case ref == "clone":
		var b struct {
			Source string `json:"source_volume_ref"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		n.cloned = append(n.cloned, b.Source)
		reply(map[string]string{"id": "c"})
	case r.URL.Path == "/v1/vms":
		n.asked++
		if n.full {
			http.Error(w, "vm count quota exceeded", http.StatusForbidden)
			return
		}
		var b struct{ Shares []string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		n.shares = append(n.shares, b.Shares)
		reply(map[string]string{"id": "vm"})
	default:
		reply(map[string]string{"id": "x"})
	}
}

func (n *driveNexus) with(f func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f()
}

type resourceEnv struct {
	*harness.Env
	c     *harness.Client
	nexus *driveNexus
	prj   map[string]string // project IDs by name
}

func newResourceEnv(t *testing.T) *resourceEnv {
	t.Helper()
	e := newResourceEnvWithoutNexus(t)
	e.useNexus(t)
	return e
}

// newResourceEnvWithoutNexus starts Flow without a worker runtime, so that it
// imports no owners yet, as before an upgrade.
func newResourceEnvWithoutNexus(t *testing.T) *resourceEnv {
	t.Helper()
	e := &resourceEnv{nexus: &driveNexus{}, prj: map[string]string{}}
	e.Env = harness.NewEnv(t, nexusAdmins(t, "dev"))
	t.Cleanup(func() { e.Cleanup(t) })
	e.c = harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	for _, name := range []string{"alpha", "beta"} {
		e.prj[name] = e.post(t, "/v1/projects", map[string]any{"name": name, "channel_name": "#" + name})
	}
	return e
}

// useNexus sets the fake Nexus as the node of the workers, as the flags only do
// that at the very first start, and restarts Flow with the runtime and extraArgs.
func (e *resourceEnv) useNexus(t *testing.T, extraArgs ...string) {
	t.Helper()
	srv := httptest.NewServer(e.nexus)
	t.Cleanup(srv.Close)
	changeOrigins(t, e.c, "add", srv.URL, forWorkers)
	change := urlsPatch(srv.URL)
	change["nexus_vm_image"] = "e2e-worker"
	change["nexus_worker_shares"] = map[string]any{"shares": []string{}}
	changeSettings(t, e.c, change, "")
	e.Daemon.AddEnv("FLOW_E2E_WORKER_NEXUS_URL=" + srv.URL)
	e.Daemon.Restart(t, extraArgs...)
}

// own replaces the owners ("instance:<ID>", "project:<ID>") of a resource
// ("share:<name>", "drive:<name>").
func (e *resourceEnv) own(t *testing.T, resource string, owners ...string) {
	t.Helper()
	list := []map[string]string{}
	for _, o := range owners {
		kind, id, _ := strings.Cut(o, ":")
		list = append(list, map[string]string{"kind": kind, "id": id})
	}
	kind, name, _ := strings.Cut(resource, ":")
	expect(t, e.c, http.StatusOK, "PUT", "/v1/worker-resources", map[string]any{"kind": kind, "name": name, "owners": list}, nil)
}

type ownedResource struct {
	Kind, Name string
	Owners     []struct{ Kind, ID string }
}

func ownerLines(list []ownedResource) []string {
	out := []string{}
	for _, r := range list {
		line := r.Kind + ":" + r.Name
		for _, o := range r.Owners {
			line += " " + o.Kind + ":" + o.ID
		}
		out = append(out, line)
	}
	return out
}

func (e *resourceEnv) post(t *testing.T, path string, body any) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if status, resp, err := e.c.PostJSON(path, body, &out); err != nil || status != http.StatusCreated {
		t.Fatalf("POST %s: status=%d body=%s err=%v", path, status, resp, err)
	}
	return out.ID
}

func runtimeConfigs(cfg map[string]any) []map[string]any {
	return []map[string]any{{"adapter_type": "runtime", "config": cfg}}
}

func instanceBody(project string, cfg map[string]any) map[string]any {
	return map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "w",
		"project_id": project, "integration_configs": runtimeConfigs(cfg)}
}

// limit gives alpha and beta each their own drives, and only alpha the media
// share.
func (e *resourceEnv) limit(t *testing.T) {
	t.Helper()
	for name, id := range e.prj {
		e.own(t, "drive:"+name+"-state", "project:"+id)
		e.own(t, "drive:"+name+"-secrets", "project:"+id)
	}
	e.own(t, "share:media", "project:"+e.prj["alpha"])
}

// start creates an item and moves it into the worker step.
func (e *resourceEnv) start(t *testing.T, inst, repo string) string {
	t.Helper()
	id := e.post(t, "/v1/instances/"+inst+"/items", map[string]any{"title": "w", "fields": map[string]any{"combine_repo": repo}})
	moveItem(t, e.c, id, "trn_df_start")
	return id
}

type workerState struct {
	State string `json:"state"`
	Error string `json:"last_spawn_error"`
}

// starts starts an item's worker and returns the drives that were cloned for it.
func (e *resourceEnv) starts(t *testing.T, inst, repo string) (cloned []string) {
	t.Helper()
	var before int
	e.nexus.with(func() { before, e.nexus.cloned = len(e.nexus.shares), nil })
	e.start(t, inst, repo)
	eventually(t, "worker VM", func() (ok bool) {
		e.nexus.with(func() { ok, cloned = len(e.nexus.shares) > before, slices.Clone(e.nexus.cloned) })
		return ok
	})
	return cloned
}

func (e *resourceEnv) waitFor(t *testing.T, item, state string) workerState {
	t.Helper()
	var got workerState
	eventually(t, "worker state "+state, func() bool {
		got = workerState{}
		_, _, err := e.c.GetJSON("/v1/items/"+item+"/worker", &got)
		return err == nil && got.State == state
	})
	return got
}

func TestWorkerResources_Starts(t *testing.T) {
	e := newResourceEnv(t)
	beta := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], map[string]any{}))
	thief := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], map[string]any{"secrets_drive": "id-alpha-secrets"}))
	media := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], map[string]any{"shares": []string{"media"}}))
	alpha := e.post(t, "/v1/instances", instanceBody(e.prj["alpha"], map[string]any{"shares": []string{" media "}, "master_drive": "id-alpha-state"}))

	// While it owns the drives, beta's start is allowed, and a full node queues it.
	e.own(t, "drive:alpha-state", "instance:"+beta)
	e.own(t, "drive:alpha-secrets", "instance:"+beta)
	e.nexus.with(func() { e.nexus.full = true })
	queued := e.start(t, beta, "alpha")
	e.waitFor(t, queued, "waiting_for_slot")
	e.nexus.with(func() {
		if !slices.Equal(e.nexus.cloned, []string{"id-alpha-state", "id-alpha-secrets"}) {
			t.Errorf("own drives: cloned %v", e.nexus.cloned)
		}
		e.nexus.full, e.nexus.cloned = false, nil
	})

	e.limit(t)
	e.Daemon.Restart(t) // tries the queued start at once
	refused := func(what, item, resource string) {
		t.Helper()
		got := e.waitFor(t, item, "spawn_failed")
		if !strings.Contains(got.Error, `"`+resource+`" is not allowed`) || strings.Contains(got.Error, "prj_") || strings.Contains(got.Error, "ins_") {
			t.Errorf("%s: error = %q", what, got.Error)
		}
	}
	refused("queued before the owner changed", queued, "alpha-state")
	refused("item field", e.start(t, beta, "alpha"), "alpha-state")
	refused("drive ID in the config", e.start(t, thief, "beta"), "id-alpha-secrets")
	refused("share in the config", e.start(t, media, "beta"), "media")
	before := spawnFailures(t, e.c, beta)
	if status, body, err := e.c.PostJSON("/v1/items/"+queued+"/worker/restart", nil, nil); err != nil || status/100 != 2 {
		t.Fatalf("restart: status=%d body=%s err=%v", status, body, err)
	}
	eventually(t, "failure after a restart", func() bool { return spawnFailures(t, e.c, beta) == before+1 })
	e.nexus.with(func() {
		if len(e.nexus.cloned) != 0 || len(e.nexus.shares) != 0 {
			t.Errorf("refused starts cloned %v, created VMs with %v", e.nexus.cloned, e.nexus.shares)
		}
	})

	e.start(t, alpha, "alpha")
	eventually(t, "allowed start", func() (ok bool) {
		e.nexus.with(func() { ok = len(e.nexus.shares) == 1 })
		return ok
	})
	e.nexus.with(func() {
		if !slices.Equal(e.nexus.cloned, []string{"id-alpha-state", "id-alpha-secrets"}) || !slices.Equal(e.nexus.shares[0], []string{"media"}) {
			t.Errorf("cloned %v, shares %v", e.nexus.cloned, e.nexus.shares)
		}
	})

	// With the setting off, the same drives that were refused are used.
	expect(t, e.c, http.StatusOK, "PATCH", "/v1/instances/"+beta, map[string]any{"integration_configs": runtimeConfigs(map[string]any{"keep_resources_in_scope": false})}, nil)
	if got := e.starts(t, beta, "alpha"); !slices.Equal(got, []string{"alpha-state", "id-alpha-secrets"}) {
		t.Errorf("setting off: cloned %v", got)
	}
	if n := auditCount(t, e.c, "worker_resource_scope_changed", beta); n != 1 {
		t.Errorf("%d audit events for the setting, want 1", n)
	}
}

// The first start with a Nexus runtime gives instances the drives they name.
func TestWorkerResources_Import(t *testing.T) {
	e := newResourceEnvWithoutNexus(t)
	one := e.post(t, "/v1/instances", instanceBody(e.prj["alpha"], map[string]any{"repo": "alpha", "shares": []string{"media"}}))
	two := e.post(t, "/v1/instances", instanceBody(e.prj["alpha"], map[string]any{"repo": "other", "secrets_drive": "id-alpha-secrets"}))
	thief := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], map[string]any{"repo": "alpha"}))
	var flag []string
	for _, r := range []string{"drive:alpha-state", "drive:alpha-secrets", "drive:other-state", "drive:unnamed-state", "share:media"} {
		flag = append(flag, r+"="+e.prj["alpha"])
	}
	// While Nexus fails, Flow starts but imports nothing; the next start does.
	e.nexus.with(func() { e.nexus.down = true })
	e.useNexus(t, "--worker-resource-projects", strings.Join(flag, ","))
	var none []ownedResource
	expect(t, e.c, http.StatusOK, "GET", "/v1/worker-resources", nil, &none)
	if n := auditCount(t, e.c, "worker_resources_imported", ""); n != 0 || len(none) != 0 {
		t.Fatalf("imported %v (%d events) while Nexus failed", none, n)
	}
	e.nexus.with(func() { e.nexus.down = false })
	e.Daemon.Restart(t, "--worker-resource-projects", strings.Join(flag, ","))

	both := []string{"instance:" + one, "instance:" + two}
	slices.Sort(both)
	want := []string{"drive:alpha-secrets " + strings.Join(both, " "), "drive:alpha-state instance:" + one, "drive:other-state instance:" + two,
		"drive:unnamed-state", "share:media instance:" + one}
	list := func(what string, want []string) {
		t.Helper()
		var got []ownedResource
		expect(t, e.c, http.StatusOK, "GET", "/v1/worker-resources", nil, &got)
		if lines := ownerLines(got); !slices.Equal(lines, want) {
			t.Fatalf("%s: got %q, want %q", what, lines, want)
		}
	}
	list("imported", want)
	if n := auditCount(t, e.c, "worker_resources_imported", ""); n != 1 {
		t.Errorf("%d import events, want 1", n)
	}
	var check struct {
		Refused []struct {
			InstanceID string `json:"instance_id"`
			Name       string
		}
		Shared, Unowned []ownedResource
	}
	expect(t, e.c, http.StatusOK, "GET", "/v1/worker-resources/check", nil, &check)
	var refused []string
	for _, r := range check.Refused {
		refused = append(refused, r.InstanceID+" "+r.Name)
	}
	if !slices.Equal(refused, []string{thief + " alpha-state", thief + " alpha-secrets"}) ||
		!slices.Equal(ownerLines(check.Shared), want[:1]) || !slices.Equal(ownerLines(check.Unowned), []string{"drive:unnamed-state"}) {
		t.Errorf("check = %+v", check)
	}

	if got := e.starts(t, one, "alpha"); !slices.Equal(got, []string{"id-alpha-state", "id-alpha-secrets"}) {
		t.Errorf("one: cloned %v", got)
	}
	if got := e.starts(t, two, "alpha"); !slices.Equal(got, []string{"id-other-state", "id-alpha-secrets"}) {
		t.Errorf("two: cloned %v", got)
	}
	if got := e.waitFor(t, e.start(t, thief, "alpha"), "spawn_failed"); !strings.Contains(got.Error, `"alpha-state" is not allowed`) {
		t.Errorf("thief: error = %q", got.Error)
	}

	// Later starts of Flow import nothing, whatever the flag says.
	e.own(t, "drive:unnamed-state", "project:"+e.prj["beta"])
	e.own(t, "share:media")
	e.Daemon.Restart(t, "--worker-resource-projects", "drive:late-state="+e.prj["beta"])
	list("after a restart", append(slices.Clone(want[:3]), "drive:unnamed-state project:"+e.prj["beta"]))
	if out := e.Daemon.LogText(); !strings.Contains(out, "--worker-resource-projects is deprecated") {
		t.Error("no deprecation warning in the log")
	}
}

// An upgrade refuses no credential share that routed workers used before it, and
// the new version can say beforehand what it will refuse.
func TestWorkerResources_UpgradeRouted(t *testing.T) {
	e := newResourceEnvWithoutNexus(t)
	var hiveDown atomic.Bool
	hive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerRuntimeImage(w, r) {
			return
		}
		if r.URL.Path != "/v1/profiles/resolve-candidates" || hiveDown.Load() {
			http.Error(w, `{"detail":"no answer"}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"strategy":"s","candidates":[{"id":"claude-work:m","credential_source":"auth_share","allot":{"account":"claude-work"},`+
			`"profile":{"runtime":"native","model":"m","credential_ref":"claude-work"}}]}`)
	}))
	t.Cleanup(hive.Close)
	routed := map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		routed[name] = e.post(t, "/v1/instances", instanceBody(e.prj[name], map[string]any{"repo": name}))
	}

	// The version before the upgrade does not know worker resources.
	target, _ := url.Parse(e.Daemon.BaseURL())
	proxy := httputil.NewSingleHostReverseProxy(target)
	oldVersion := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("the dry run sent %s %s", r.Method, r.URL.Path)
		}
		if strings.HasPrefix(r.URL.Path, "/v1/worker-resources") {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(oldVersion.Close)
	nexusSrv := httptest.NewServer(e.nexus)
	t.Cleanup(nexusSrv.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte(e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")), 0o600); err != nil {
		t.Fatal(err)
	}
	// alpha's project may use the share, and beta's may not, as before.
	daemonFlags := []string{"--hive-url", hive.URL, "--worker-resource-projects", "share:claude-work=" + e.prj["alpha"]}
	dryRun := func() (int, string) {
		dir := t.TempDir()
		code, out, errOut := runFlowCLI(t, e.Daemon.Binary(), dir, dir, []string{"FLOW_E2E_WORKER_NEXUS_URL=" + nexusSrv.URL},
			slices.Concat([]string{"worker-resources", "check", "--dry-run", "--url", oldVersion.URL, "--token-file", tok, "--"}, daemonFlags)...)
		return code, out + errOut
	}
	code, out := dryRun()
	if code != 0 || !strings.Contains(out, "1 refused, 0 shared, 0 unowned, 0 unchecked") || !strings.Contains(out, "dry run over 2 instances") ||
		!strings.Contains(out, "share:claude-work  "+routed["beta"]) {
		t.Fatalf("dry run: exit %d\n%s", code, out)
	}
	hiveDown.Store(true)
	if code, out := dryRun(); code == 0 || !strings.Contains(out, "resolve the routing candidates") {
		t.Errorf("a dry run without Hive: exit %d\n%s", code, out)
	}
	if n := auditCount(t, e.c, "worker_resources_imported", ""); n != 0 {
		t.Fatalf("the dry run imported owners")
	}

	// While Hive does not answer, a start waits instead of failing.
	e.useNexus(t, daemonFlags...)
	item := e.start(t, routed["alpha"], "alpha")
	e.waitFor(t, item, "waiting_for_slot")
	hiveDown.Store(false)
	e.Daemon.Restart(t)
	eventually(t, "the start after the import", func() (ok bool) {
		e.nexus.with(func() { ok = len(e.nexus.shares) == 1 && slices.Equal(e.nexus.shares[0], []string{"claude-work"}) })
		return ok
	})
	if n := spawnFailures(t, e.c, routed["alpha"]); n != 0 {
		t.Errorf("%d refused starts of alpha", n)
	}
	var got []ownedResource
	expect(t, e.c, http.StatusOK, "GET", "/v1/worker-resources?kind=share", nil, &got)
	if lines := ownerLines(got); !slices.Equal(lines, []string{"share:claude-work instance:" + routed["alpha"]}) {
		t.Errorf("imported %q", lines)
	}
	// As the dry run said.
	if got := e.waitFor(t, e.start(t, routed["beta"], "beta"), "spawn_failed"); !strings.Contains(got.Error, "no routing candidate") {
		t.Errorf("beta: error = %q", got.Error)
	}
}

// Routed workers may use the credential share that Hive names, without an owner,
// if their agent is in the Hive team that owns the project. An owner record of
// the account decides, in whichever form it names it.
func TestWorkerResources_ProfileShares(t *testing.T) {
	e := newResourceEnvWithoutNexus(t)
	var share atomic.Value
	share.Store("workfort-auth/claude-work")
	var teams atomic.Value // the answer of the team directory, "" for an error
	team := func(slug, agent string, projects ...string) string {
		var owned []string
		for _, p := range projects {
			owned = append(owned, `{"id":"`+p+`","name":"x"}`)
		}
		return `{"id":"tm_` + slug + `","slug":"` + slug + `","members":[{"kind":"agent","principal":"` + agent + `","username":"` + agent + `"}],"projects":[` + strings.Join(owned, ",") + `]}`
	}
	setTeams := func(list ...string) { teams.Store(`{"teams":[` + strings.Join(list, ",") + `]}`) }
	setTeams(team("own", "agt_1", e.prj["alpha"], e.prj["beta"]))
	hive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answerRuntimeImage(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/directory/teams":
			if teams.Load() == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			_, _ = io.WriteString(w, teams.Load().(string))
			return
		case "/v1/profiles/resolve-candidates":
		default:
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"agent_id":"agt_1","strategy":"s","candidates":[{"id":"claude-work:m","credential_source":"auth_share","credential_share":"`+share.Load().(string)+`",`+
			`"allot":{"account":"claude-work"},"profile":{"runtime":"native","model":"m","credential_ref":"claude-work"}}]}`)
	}))
	t.Cleanup(hive.Close)
	e.useNexus(t, "--hive-url", hive.URL)
	e.limit(t)
	routed := map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		routed[name] = e.post(t, "/v1/instances", instanceBody(e.prj[name], map[string]any{"repo": name}))
	}
	starts := func(name, want string) {
		t.Helper()
		e.starts(t, routed[name], name)
		e.nexus.with(func() {
			if got := e.nexus.shares[len(e.nexus.shares)-1]; !slices.Equal(got, []string{want}) {
				t.Errorf("%s: shares %v, want %s", name, got, want)
			}
		})
	}
	refusedStart := func(what string) {
		t.Helper()
		if got := e.waitFor(t, e.start(t, routed["alpha"], "alpha"), "spawn_failed"); !strings.Contains(got.Error, "no routing candidate") {
			t.Errorf("%s: error = %q", what, got.Error)
		}
	}
	audited := func(want int) {
		t.Helper()
		eventually(t, "audit of the first use", func() bool { return auditCount(t, e.c, "worker_share_implicitly_used", routed["alpha"]) >= want })
		if n := auditCount(t, e.c, "worker_share_implicitly_used", routed["alpha"]); n != want {
			t.Errorf("%d audit events, want %d", n, want)
		}
	}
	type use struct {
		InstanceID string `json:"instance_id"`
		Name       string
	}
	check := func(what string, implicit, refused []use, reason string) {
		t.Helper()
		var got struct{ Implicit, Refused []use }
		expect(t, e.c, http.StatusOK, "GET", "/v1/worker-resources/check", nil, &got)
		var reasons struct{ Refused []struct{ Reason string } }
		expect(t, e.c, http.StatusOK, "GET", "/v1/worker-resources/check", nil, &reasons)
		for _, r := range reasons.Refused {
			if !strings.Contains(r.Reason, reason) || (reason == "") != (r.Reason == "") {
				t.Errorf("%s: reason = %q, want %q", what, r.Reason, reason)
			}
		}
		for _, list := range [][]use{got.Implicit, got.Refused, implicit, refused} {
			slices.SortFunc(list, func(a, b use) int { return strings.Compare(a.InstanceID, b.InstanceID) })
		}
		if !slices.Equal(got.Implicit, implicit) || !slices.Equal(got.Refused, refused) {
			t.Errorf("%s: check = %+v", what, got)
		}
	}
	alpha := func() use { return use{routed["alpha"], share.Load().(string)} }
	beta := func() use { return use{routed["beta"], share.Load().(string)} }

	check("no owner", []use{alpha(), beta()}, nil, "")
	starts("alpha", "workfort-auth/claude-work")
	audited(1)
	starts("alpha", "workfort-auth/claude-work")
	eventually(t, "the second start's audit", func() bool { return auditCount(t, e.c, "worker_spawned", routed["alpha"]) == 2 })
	audited(1)

	e.own(t, "share:claude-work", "instance:"+routed["beta"])
	check("beta owns it", nil, []use{{routed["alpha"], "claude-work"}}, "")
	refusedStart("beta owns it")
	starts("beta", "claude-work") // by Flow's settings, as before
	if n := auditCount(t, e.c, "worker_share_implicitly_used", routed["beta"]); n != 0 {
		t.Errorf("%d audit events for an owned share", n)
	}

	e.own(t, "share:claude-work")
	share.Store("claude-work")
	check("the bare name", []use{alpha(), beta()}, nil, "")
	starts("alpha", "claude-work")
	audited(2)

	for _, tc := range []struct {
		what, reason string
		teams        []string // nil for an error
	}{
		{"another team's agent", "is not a member of team", []string{team("own", "agt_2", e.prj["alpha"], e.prj["beta"]), team("other", "agt_1", "prj_other")}},
		{"a project without a team", "has no owning Hive team", []string{team("own", "agt_1", "prj_other")}},
		{"no answer", "teams could not be read", nil},
	} {
		if setTeams(tc.teams...); tc.teams == nil {
			teams.Store("")
		}
		check(tc.what, nil, []use{alpha(), beta()}, tc.reason)
		refusedStart(tc.what)
	}
	audited(2)
	e.own(t, "share:claude-work", "instance:"+routed["alpha"])
	starts("alpha", "claude-work") // an owner needs no team
	audited(2)
}

func spawnFailures(t *testing.T, c *harness.Client, inst string) int {
	t.Helper()
	return auditCount(t, c, "worker_spawn_failed", inst)
}

func auditCount(t *testing.T, c *harness.Client, event, inst string) int {
	t.Helper()
	var got struct {
		Events []struct{} `json:"events"`
	}
	if status, body, err := c.GetJSON("/v1/audit?event_type="+event+"&workflow_id="+inst, &got); err != nil || status != http.StatusOK {
		t.Fatalf("audit: status=%d body=%s err=%v", status, body, err)
	}
	return len(got.Events)
}

func TestWorkerResources_ConfigSave(t *testing.T) {
	e := newResourceEnv(t)
	old := map[string]any{"repo": "alpha", "shares": []string{"media"}}
	existing := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], old))
	e.limit(t)

	save := func(what string, want int, do func() (int, []byte, error)) {
		t.Helper()
		status, body, err := do()
		if err != nil || status != want || strings.Contains(string(body), "alpha-state=") ||
			(want == http.StatusForbidden && (!strings.Contains(string(body), "is not allowed") || strings.Contains(string(body), "prj_"))) {
			t.Errorf("%s: status=%d body=%s err=%v, want %d", what, status, body, err, want)
		}
	}
	create := func(project string, cfg map[string]any) func() (int, []byte, error) {
		return func() (int, []byte, error) {
			return e.c.PostJSON("/v1/instances", instanceBody(e.prj[project], cfg), nil)
		}
	}
	patch := func(body map[string]any) func() (int, []byte, error) {
		return func() (int, []byte, error) { return e.c.PatchJSON("/v1/instances/"+existing, body, nil) }
	}
	save("own resources", http.StatusCreated, create("alpha", old))
	save("own drive by ID", http.StatusCreated, create("beta", map[string]any{"master_drive": "id-beta-state"}))
	save("nobody's drives", http.StatusCreated, create("beta", map[string]any{"repo": "new"}))
	save("setting of the wrong type", http.StatusUnprocessableEntity, create("beta", map[string]any{"keep_resources_in_scope": "no"}))
	save("setting off", http.StatusCreated, create("beta", map[string]any{"repo": "alpha", "keep_resources_in_scope": false}))
	save("other project's drives", http.StatusForbidden, create("beta", map[string]any{"repo": "alpha"}))
	save("other project's drive by ID", http.StatusForbidden, create("beta", map[string]any{"secrets_drive": "id-alpha-secrets"}))
	save("other project's share", http.StatusForbidden, create("beta", map[string]any{"shares": []string{"media"}}))
	two := append(runtimeConfigs(map[string]any{"repo": "beta"}), runtimeConfigs(map[string]any{"keep_resources_in_scope": false})...)
	body := instanceBody(e.prj["beta"], nil)
	body["integration_configs"] = two
	save("new with two runtime configs", http.StatusUnprocessableEntity, func() (int, []byte, error) { return e.c.PostJSON("/v1/instances", body, nil) })
	save("two runtime configs", http.StatusUnprocessableEntity, patch(map[string]any{"integration_configs": two}))
	save("rename", http.StatusOK, patch(map[string]any{"name": "new"}))
	save("unchanged resources", http.StatusOK, patch(map[string]any{"integration_configs": append(runtimeConfigs(old),
		map[string]any{"adapter_type": "combine", "config": map[string]any{"repo": "beta"}})}))
	save("new share", http.StatusForbidden, patch(map[string]any{"integration_configs": runtimeConfigs(map[string]any{"repo": "alpha", "shares": []string{"other"}})}))
	save("own drives again", http.StatusOK, patch(map[string]any{"integration_configs": runtimeConfigs(map[string]any{"repo": "beta"})}))
}
