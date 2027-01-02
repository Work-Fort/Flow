// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// Two forts, each with a real Flow and a real Combine of its own, with their own
// logins and databases. Fort A (the source) hands issues and fixes to fort B (the
// target). The only things that cross are what these tests send as the peer, and
// the target Combine asking the source Combine about an offer.

const (
	// peerA is who fort A signs in as at the Flow of fort B.
	peerA = "peer-a"
	// peerX stands for a fort whose Combine vouches for any bundle.
	peerX = "peer-x"
	// fetcherB is who fort B is at the Combine of fort A.
	fetcherB = "combine-fort-b"

	quarantined = "REVISION_IMPORT_STATUS_QUARANTINED"
	promotedAs  = "REVISION_IMPORT_STATUS_PROMOTED"
)

// policyForge stands in front of the target Combine and does what needs an app on a
// real forge: publishing under a policy. It pushes to the upstream of the tests.
type policyForge struct {
	source, upstream string // repositories

	mu     sync.Mutex
	lose   bool // the next push doesn't arrive, and has no answer
	pushes []policyPush
	prs    int
}

type policyPush struct {
	SourceBranch        string `json:"source_branch"`
	CreateDefaultBranch bool   `json:"create_default_branch"`
	Context             struct {
		Target struct {
			BaseRef         string `json:"base_ref"`
			ExpectedHeadSHA string `json:"expected_head_sha"`
		} `json:"target"`
	} `json:"context"`
}

func (p *policyForge) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	answer := map[string]any{"operation": map[string]any{"operation_id": "op-" + r.PathValue("action"), "state": "PROVISIONING_STEP_STATE_SUCCEEDED"}}
	switch r.PathValue("action") {
	case "publish-branch":
		var push policyPush
		if err := json.NewDecoder(r.Body).Decode(&push); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p.pushes = append(p.pushes, push)
		if p.lose {
			p.lose = false
			panic(http.ErrAbortHandler)
		}
		refs, err := gitIn(p.upstream, "for-each-ref")
		if err == nil && push.CreateDefaultBranch && refs != "" {
			err = fmt.Errorf("the upstream is not empty: %s", refs)
		}
		if err == nil {
			t := push.Context.Target
			_, err = gitIn(p.source, "push", "-q", p.upstream, t.ExpectedHeadSHA+":refs/heads/"+t.BaseRef)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	case "upstream-pull-requests":
		p.prs++
		answer["pull_request"] = map[string]any{"provider": "github", "upstream_repo_id": "gh-900", "pr_number": "42"}
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func (p *policyForge) calls() (pushes []policyPush, prs int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pushes), p.prs
}

type twoForts struct {
	*testing.T
	ca *harness.CA

	sourceFlow, targetFlow       *harness.Env
	sourceCombine, targetCombine *harness.CombineDaemon
	sourceMTLS                   string // where the source Combine takes peers
	upstream                     *harness.GitUpstream
	forge                        *policyForge   // of the target
	nexus                        *statefulNexus // of the target

	board string // instance of the target with its everyday board
	fixes string // instance of the target for fix offers

	work                   string // a clone of the source with everything in it
	base, head             string
	chain                  []string // base..head
	secrets                map[string]string
	sourceRepo, targetRepo string // IDs of "app"

	locals []string // items of the target that nobody else made

	mu      sync.Mutex
	vouched map[string]map[string]any // offers of fort X
}

// reply is what a daemon answered.
type reply struct {
	status int
	raw    []byte
	body   map[string]any
}

func (r reply) str(field string) string { s, _ := r.body[field].(string); return s }

func (r reply) obj(field string) reply {
	m, _ := r.body[field].(map[string]any)
	return reply{status: r.status, raw: r.raw, body: m}
}

// code is the error code of either service.
func (r reply) code() string {
	return strings.TrimPrefix(r.str("code"), "REVISION_TRANSFER_ERROR_CODE_")
}

// wrong returns the fields that a refusal names.
func (r reply) wrong() []string {
	var out []string
	list, _ := r.body["errors"].([]any)
	for _, e := range list {
		m, _ := e.(map[string]any)
		out = append(out, fmt.Sprint(m["location"]))
	}
	slices.Sort(out)
	return out
}

func call(client *http.Client, method, url, token, kind string, body []byte) (reply, error) {
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return reply{}, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	resp, err := client.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer resp.Body.Close()
	r := reply{status: resp.StatusCode}
	if r.raw, err = io.ReadAll(resp.Body); err != nil {
		return r, err
	}
	_ = json.Unmarshal(r.raw, &r.body) // lists and Git answers stay raw
	return r, nil
}

var fortClient = &http.Client{Timeout: time.Minute}

func (f *twoForts) send(method, url, token string, body any) reply {
	f.Helper()
	r, err := trySend(method, url, token, body)
	if err != nil {
		f.Fatalf("%s %s: %v", method, url, err)
	}
	return r
}

// trySend is send for any goroutine.
func trySend(method, url, token string, body any) (reply, error) {
	var raw []byte
	kind := ""
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return reply{}, err
		}
		kind = "application/json"
	}
	return call(fortClient, method, url, token, kind, raw)
}

// flowToken signs name in at a Flow. The lead is the only one who may approve.
func flowToken(env *harness.Env, name string) string {
	var groups []string
	if name == "lead" {
		groups = []string{"reviewers"}
	}
	return env.JWKS.SignJWTWithGroups("id-"+name, name, name, groups)
}

// flow calls the Flow of the target.
func (f *twoForts) flow(who, method, path string, body any) reply {
	f.Helper()
	return f.send(method, f.targetFlow.Daemon.BaseURL()+path, flowToken(f.targetFlow, who), body)
}

func (f *twoForts) combine(d *harness.CombineDaemon, who, method, path string, body any) reply {
	f.Helper()
	return f.send(method, d.BaseURL()+"/api/v1"+path, d.Token(who), body)
}

func (f *twoForts) want(what string, r reply, status int, code string) reply {
	f.Helper()
	if r.status != status || r.code() != code {
		f.Fatalf("%s = %d %s, want %d %q", what, r.status, r.raw, status, code)
	}
	return r
}

func gitIn(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com", "GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (f *twoForts) git(dir string, args ...string) string {
	f.Helper()
	out, err := gitIn(dir, args...)
	if err != nil {
		f.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

// commit makes a branch at from with one commit for each file, and returns them.
func (f *twoForts) commit(branch, from string, files ...string) []string {
	f.Helper()
	f.git(f.work, "checkout", "-q", "-f", "-B", branch, from)
	var out []string
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(f.work, name), []byte("content of "+name+" on "+branch+"\n"), 0o600); err != nil {
			f.Fatal(err)
		}
		f.git(f.work, "add", "-A")
		f.git(f.work, "commit", "-q", "-m", "add "+name)
		out = append(out, f.git(f.work, "rev-parse", "HEAD"))
	}
	return out
}

func (f *twoForts) push(d *harness.CombineDaemon, refs ...string) {
	f.Helper()
	f.git(f.work, append([]string{"-c", "http.extraHeader=Authorization: Bearer " + d.Token("root"), "push", "-q", "--force", d.BaseURL() + "/app.git"}, refs...)...)
}

// fetch asks the target Combine for a commit or branch, into an empty repository.
func (f *twoForts) fetch(who, what string) (string, error) {
	f.Helper()
	dir := f.TempDir()
	f.git(dir, "init", "-q")
	out, err := gitIn(dir, "-c", "http.extraHeader=Authorization: Bearer "+f.targetCombine.Token(who), "fetch", "-q", f.targetCombine.BaseURL()+"/app.git", what)
	if err != nil {
		return out, err
	}
	return gitIn(dir, "rev-parse", "FETCH_HEAD")
}

func grant(who, repo string, capabilities ...string) map[string]any {
	return map[string]any{"repo": repo, "principals": []string{who}, "capabilities": capabilities}
}

// allowPeers sets the policy of the target Flow.
func (f *twoForts) allowPeers(peers ...string) {
	f.Helper()
	rules := []any{map[string]any{"project": "*", "principals": []string{"dev", "lead"}, "capabilities": []string{"*"}}}
	if len(peers) > 0 {
		rules = append(rules, map[string]any{"project": "*", "principals": peers, "capabilities": []string{"peer:intake"}})
	}
	f.want("policy", f.flow("kazw", "POST", "/v1/policy/import", map[string]any{"flow": rules}), http.StatusOK, "")
}

// peers is the list of peers of an instance: name of the peer, its fort and who we
// are at its Combine.
func peers(entries ...[3]string) map[string]any {
	list := []any{}
	for _, e := range entries {
		list = append(list, map[string]any{"principal": "id-" + e[0], "source_fort_id": e[1], "combine_fetch_peer_principal": e[2]})
	}
	return map[string]any{"adapter_type": "peer_intake", "config": map[string]any{"peers": list}}
}

var usualPeers = peers([3]string{peerA, "fort_a", fetcherB}, [3]string{"peer-c", "fort_c", "combine-fort-b-at-c"}, [3]string{peerX, "fort_x", fetcherB})

// configs make an instance start everything by itself.
func configs(peerList map[string]any) []map[string]any {
	return []map[string]any{
		{"adapter_type": "combine", "config": map[string]any{"repo": "app", "default_base": "main"}},
		{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s",
			"auto_start": true, "max_parallel": 50, "worker_identity": "flow-worker", "worker_steps": []string{"in_progress"}}},
		peerList,
	}
}

// instance creates an instance of the target with a rule for every new item.
func (f *twoForts) instance(template, name string) string {
	f.Helper()
	return f.want("instance "+name, f.flow("dev", "POST", "/v1/instances", map[string]any{
		"template_id": template, "team_id": "team-eng", "name": name, "integration_configs": configs(usualPeers),
		"rules": []any{map[string]any{"key": "announce", "on": "item.created", "do": []any{map[string]any{"post": map[string]any{"channel": "rules", "text": "New item {{item.id}}"}}}}},
	}), http.StatusCreated, "").str("id")
}

// fixTemplate creates a workflow that takes fix offers. approval changes the
// settings of its gate.
func (f *twoForts) fixTemplate(name string, approval map[string]any) string {
	f.Helper()
	id := f.want("template", f.flow("dev", "POST", "/v1/templates", map[string]any{"name": name}), http.StatusCreated, "").str("id")
	p := func(key string) string { return key + "_" + id }
	gate := map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "reviewers", "rejection_step_id": p("in_progress"),
		"subject": map[string]any{"kind": "peer-revision"}}
	maps.Copy(gate, approval)
	maps.DeleteFunc(gate, func(_ string, v any) bool { return v == nil })
	var steps, transitions []any
	for i, key := range []string{"triage", "in_progress", "local_review", "publish_gate", "published"} {
		step := map[string]any{"id": p(key), "key": key, "name": key, "type": "task", "position": i}
		if key == "publish_gate" {
			step["type"], step["approval"] = "gate", gate
		}
		steps = append(steps, step)
	}
	for _, tr := range [][3]string{{"start", "triage", "in_progress"}, {"review", "in_progress", "local_review"}, {"rework", "local_review", "in_progress"},
		{"requeue", "in_progress", "triage"}, {"gate", "local_review", "publish_gate"}, {"publish", "publish_gate", "published"}} {
		transitions = append(transitions, map[string]any{"id": p(tr[0]), "key": tr[0], "name": tr[0], "from_step_id": p(tr[1]), "to_step_id": p(tr[2])})
	}
	f.want("template steps", f.flow("dev", "PATCH", "/v1/templates/"+id, map[string]any{"steps": steps, "transitions": transitions,
		"integration_hooks": []any{map[string]any{"id": p("hook"), "transition_id": p("publish"), "event": "transition", "adapter_type": "combine", "action": "publish_branch"}},
	}), http.StatusOK, "")
	return id
}

func newTwoForts(t *testing.T) *twoForts {
	t.Helper()
	f := &twoForts{T: t, ca: harness.NewCA(t), work: t.TempDir(), secrets: map[string]string{}, vouched: map[string]map[string]any{}, nexus: newStatefulNexus("")}

	// Both Combines, and fort X, which is only the part of one that vouches.
	addr := harness.ReservePort(t)
	f.sourceMTLS = "https://" + addr
	cert, key := f.ca.Issue(t, "combine-fort-a")
	f.sourceCombine = harness.StartCombine(t, "COMBINE_MTLS_ADDR="+addr, "COMBINE_MTLS_CERT="+cert, "COMBINE_MTLS_KEY="+key, "COMBINE_MTLS_CLIENT_CA="+f.ca.File,
		"COMBINE_TRANSFER_FORT_ID=fort_a", "COMBINE_TRANSFER_RECIPIENTS=fort_b="+fetcherB+",fort_c=combine-fort-c")
	hostile := httptest.NewUnstartedServer(http.HandlerFunc(f.vouch))
	hostile.TLS = f.ca.TLSConfig(t, "fort-x")
	hostile.StartTLS()
	t.Cleanup(hostile.Close)
	f.upstream = harness.NewGitUpstream(t, f.ca)
	cert, key = f.ca.Issue(t, fetcherB)
	f.targetCombine = harness.StartCombine(t, "COMBINE_TRANSFER_FORT_ID=fort_b",
		"COMBINE_TRANSFER_SOURCES=fort_a="+f.sourceMTLS+",fort_x="+hostile.URL,
		"COMBINE_TRANSFER_SOURCE_IDENTITIES=fort_a="+fetcherB+",fort_x="+fetcherB,
		"COMBINE_TRANSFER_CERT="+cert, "COMBINE_TRANSFER_KEY="+key, "COMBINE_TRANSFER_CA_CERT="+f.ca.File,
		"COMBINE_JOBS_UPSTREAM_SYNC=@every 1000h", "COMBINE_UPSTREAM_ALLOWED_HOSTS=127.0.0.1", "COMBINE_UPSTREAM_ALLOW_PRIVATE=true", "COMBINE_UPSTREAM_CA_CERT="+f.ca.File)

	// The source has a fix among things that are nobody else's business.
	f.git(f.work, "init", "-q", "-b", "main")
	f.git(f.work, "commit", "-q", "--allow-empty", "-m", "start")
	f.base = f.commit("main", "HEAD", "README")[0]
	f.chain = f.commit("fix", f.base, "fix-1", "fix-2")
	f.head = f.chain[1]
	f.secrets["private sibling"] = f.commit("private/plans", f.base, "plans")[0]
	f.secrets["work after the fix"] = f.commit("wip", f.head, "wip")[0]
	f.git(f.work, "checkout", "-q", "-f", "-B", "merged", f.chain[0])
	f.git(f.work, "merge", "-q", "--no-ff", "-m", "merge", "private/plans")
	f.secrets["merge"] = f.git(f.work, "rev-parse", "HEAD")
	// So that "app" doesn't have the same ID in both forts.
	f.want("repo", f.combine(f.sourceCombine, "root", "POST", "/repos", map[string]any{"name": "private", "private": true}), http.StatusCreated, "")
	for d, id := range map[*harness.CombineDaemon]*string{f.sourceCombine: &f.sourceRepo, f.targetCombine: &f.targetRepo} {
		f.want("repo", f.combine(d, "root", "POST", "/repos", map[string]any{"name": "app", "private": true}), http.StatusCreated, "")
		*id = fmt.Sprint(f.combine(d, "root", "GET", "/repos/app", nil).body["id"])
	}
	if f.sourceRepo == f.targetRepo {
		t.Fatalf("app is %s in both forts", f.sourceRepo)
	}
	f.push(f.sourceCombine, "main", "fix", "private/plans", "wip", "merged")
	f.push(f.targetCombine, "main")
	f.git(f.work, "push", "-q", f.upstream.Dir, "main")
	f.want("upstream", f.combine(f.targetCombine, "root", "PATCH", "/repos/app/upstream", map[string]any{
		"upstream_url": f.upstream.URL, "allow_trunk_push": true, "public_branches": []string{"main"}}), http.StatusOK, "")
	f.want("source policy", f.combine(f.sourceCombine, "root", "PUT", "/policy", map[string]any{"combine": []any{
		grant("offerer", "app", "revision_transfer:offer"), grant(fetcherB, "*", "revision_transfer:fetch")}}), http.StatusOK, "")
	f.want("target policy", f.combine(f.targetCombine, "root", "PUT", "/policy", map[string]any{"combine": []any{
		grant("flow", "app", "*"), grant("reader", "app", "repo:read"),
		grant("importer", "app", "revision_transfer:import"), grant("promoter", "app", "revision_transfer:promote")}}), http.StatusOK, "")

	// Both Flows.
	nexus := httptest.NewServer(f.nexus)
	t.Cleanup(nexus.Close)
	f.forge = &policyForge{source: filepath.Join(f.targetCombine.DataDir, "repos", "app.git"), upstream: f.upstream.Dir}
	target, err := url.Parse(f.targetCombine.BaseURL())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/workflow-actions/{action}", f.forge.serve)
	mux.Handle("/", httputil.NewSingleHostReverseProxy(target))
	front := httptest.NewServer(mux)
	t.Cleanup(front.Close)
	start := func(fort string, combine *harness.CombineDaemon, url string, env ...string) *harness.Env {
		e := harness.NewEnv(t, harness.WithEnvOwnDB(), harness.WithEnvDaemonEnv(append(env, "FLOW_BOOTSTRAP_ADMIN=kazw", "FLOW_COMBINE_TOKEN="+combine.Token("flow"))...),
			harness.WithEnvExtraArgs("--fort-id", fort, "--combine-url", url))
		t.Cleanup(func() { e.Cleanup(t) })
		return e
	}
	f.sourceFlow = start("fort_a", f.sourceCombine, f.sourceCombine.BaseURL())
	f.targetFlow = start("fort_b", f.targetCombine, front.URL, "FLOW_E2E_WORKER_NEXUS_URL="+nexus.URL)
	f.allowPeers("peer-a", "peer-c", "peer-x")
	f.board = f.instance("tpl_builtin_dual_forge_sdlc", "board")
	f.fixes = f.instance(f.fixTemplate("fixes", nil), "fixes")
	return f
}

// quiet checks that, of all items of the target, only those that this fort created
// got a worker or ran a rule. It creates one more in each instance and waits for
// its worker and rule, so whatever an earlier event started has started too.
// It waits until the workers run: Flow replaces a worker that it stopped in the
// middle of starting (TestWorkerStart_SurvivesFlowRestart), so a restart right
// after quiet would count as one more worker created.
func (f *twoForts) quiet(when string) {
	f.Helper()
	for _, inst := range []string{f.board, f.fixes} {
		f.locals = append(f.locals, f.want("local item", f.flow("dev", "POST", "/v1/instances/"+inst+"/items", map[string]any{"title": "Local",
			"fields": map[string]any{"combine_repo": "app", "combine_branch": "main"}}), http.StatusCreated, "").str("id"))
	}
	slices.Sort(f.locals)
	var want []string
	for _, id := range f.locals {
		want = append(want, "worker-"+strings.ReplaceAll(id, "_", "-"))
	}
	slices.Sort(want)
	running := func() bool {
		vms, _, _ := f.nexus.snapshot()
		return !slices.ContainsFunc(want, func(name string) bool { return vms[name] != "running" })
	}
	announced := func() []string {
		var out []string
		for _, m := range f.targetFlow.Sharkfin.Messages() {
			if id, ok := strings.CutPrefix(m.Body, "New item "); ok && m.Channel == "rules" {
				out = append(out, id)
			}
		}
		slices.Sort(out)
		return out
	}
	eventually(f.T, when+": workers and rules of the local items", func() bool { return running() && len(announced()) >= len(f.locals) })
	vms, _, created := f.nexus.snapshot()
	if got := slices.Sorted(maps.Keys(vms)); !slices.Equal(got, want) || created != len(want) {
		f.Fatalf("%s: workers %v (%d created), want only %v", when, got, created, want)
	}
	if got := announced(); !slices.Equal(got, f.locals) {
		f.Fatalf("%s: rules ran for %v, want only %v", when, got, f.locals)
	}
}

// fromPeers returns the items of an instance that quiet didn't create.
func (f *twoForts) fromPeers(inst string) []string {
	f.Helper()
	var list []struct {
		ID string `json:"id"`
	}
	r := f.flow("dev", "GET", "/v1/instances/"+inst+"/items", nil)
	if err := json.Unmarshal(r.raw, &list); r.status != http.StatusOK || err != nil {
		f.Fatalf("items = %d %s", r.status, r.raw)
	}
	var out []string
	for _, w := range list {
		if !slices.Contains(f.locals, w.ID) {
			out = append(out, w.ID)
		}
	}
	return out
}

func (f *twoForts) submit(who, inst string, body map[string]any) reply {
	f.Helper()
	return f.flow(who, "POST", "/v1/instances/"+inst+"/peer-intake", body)
}

// intake returns the local record of a handoff.
func (f *twoForts) intake(inst, handoff string) reply {
	f.Helper()
	r := f.want("intakes", f.flow("dev", "GET", "/v1/instances/"+inst+"/peer-intakes?page_size=200", nil), http.StatusOK, "")
	list, _ := r.body["intakes"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		if got := (reply{body: m}); got.str("handoff_id") == handoff {
			return got
		}
	}
	f.Fatalf("no intake %s in %s", handoff, r.raw)
	return reply{}
}

func (f *twoForts) decide(who, inst, handoff, decision string, body map[string]any) reply {
	f.Helper()
	return f.flow(who, "POST", "/v1/instances/"+inst+"/peer-intakes/"+f.intake(inst, handoff).str("intake_id")+"/"+decision, body)
}

// receipt is what the peer sees of a handoff, which must be no more than the
// contract has.
func (f *twoForts) receipt(who, inst, handoff string) reply {
	f.Helper()
	r := f.want("receipt", f.flow(who, "GET", "/v1/instances/"+inst+"/peer-intake/"+handoff, nil), http.StatusOK, "")
	f.onlyReceipt(r)
	return r
}

func (f *twoForts) onlyReceipt(r reply) {
	f.Helper()
	for k := range r.body {
		if !slices.Contains([]string{"handoff_id", "instance_id", "kind", "state", "payload_sha256", "public_note", "received_at", "updated_at"}, k) {
			f.Errorf("the peer sees %s: %s", k, r.raw)
		}
	}
}

// step returns the key of the step an item is at.
func (f *twoForts) step(item string) string {
	f.Helper()
	at := f.want("item", f.flow("dev", "GET", "/v1/items/"+item, nil), http.StatusOK, "").str("current_step_id")
	key, _, _ := strings.Cut(at, "_tpl_")
	return key
}

// move takes the transition of the fix workflow with key.
func (f *twoForts) move(item, key string) reply {
	f.Helper()
	at := f.flow("dev", "GET", "/v1/items/"+item, nil).str("current_step_id")
	_, tpl, _ := strings.Cut(at, "_tpl_")
	return f.flow("dev", "POST", "/v1/items/"+item+"/transition", map[string]any{"transition_id": key + "_tpl_" + tpl})
}

func (f *twoForts) at(what, item, step string) {
	f.Helper()
	if got := f.step(item); got != step {
		f.Fatalf("%s: the item is at %s, want %s", what, got, step)
	}
}

// offer makes the source Combine offer base..head to the target.
func (f *twoForts) offer(head string, change map[string]any) reply {
	f.Helper()
	req := map[string]any{"idempotency_key": "offer-" + head, "target_fort_id": "fort_b", "target_repo_id": f.targetRepo,
		"peer_principal": fetcherB, "base_sha": f.base, "head_sha": head}
	maps.Copy(req, change)
	return f.combine(f.sourceCombine, "offerer", "POST", "/repos/app/revision-offers", req)
}

// asFetcher calls the source Combine with nothing but the certificate of who.
func (f *twoForts) asFetcher(who, method, path string) reply {
	f.Helper()
	c := &http.Client{Timeout: time.Minute, Transport: &http.Transport{TLSClientConfig: f.ca.TLSConfig(f.T, who), DisableKeepAlives: true}}
	r, err := call(c, method, f.sourceMTLS+path, "", "", nil)
	if err != nil {
		f.Fatal(err)
	}
	return r
}

func (f *twoForts) download(offer reply) []byte {
	f.Helper()
	r := f.asFetcher(fetcherB, "GET", "/api/v1/revision-offers/"+offer.str("offer_id")+"/bundle")
	if r.status != http.StatusOK || sha256Hex(r.raw) != offer.str("bundle_sha256") {
		f.Fatalf("bundle = %d, %d bytes", r.status, len(r.raw))
	}
	return r.raw
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// importInto uploads a bundle to the target Combine, which asks the source about
// the offer by its ID.
func (f *twoForts) importInto(offer reply, bundle []byte) reply {
	f.Helper()
	req, err := json.Marshal(map[string]any{"idempotency_key": "import-" + offer.str("offer_id"), "source_fort_id": offer.str("source_fort_id"), "offer_id": offer.str("offer_id"),
		"approved_base_ref": "refs/heads/main", "expected_bundle_sha256": offer.str("bundle_sha256"), "expected_head_sha": offer.str("head_sha")})
	if err != nil {
		f.Fatal(err)
	}
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	for _, p := range []struct {
		name, kind string
		body       []byte
	}{{"request", "application/json", req}, {"bundle", "application/x-git-bundle", bundle}} {
		part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + p.name + `"`}, "Content-Type": {p.kind}})
		if err != nil {
			f.Fatal(err)
		}
		_, _ = part.Write(p.body)
	}
	_ = w.Close()
	d := f.targetCombine
	r, err := call(fortClient, "POST", d.BaseURL()+"/api/v1/repos/app/revision-imports", d.Token("importer"), w.FormDataContentType(), form.Bytes())
	if err != nil {
		f.Fatal(err)
	}
	return r
}

func (f *twoForts) promote(who, importID, branch, head string) reply {
	f.Helper()
	return f.combine(f.targetCombine, who, "POST", "/repos/app/revision-imports/"+importID+"/promote", map[string]any{"target_branch": branch, "expected_head_sha": head})
}

// fixOffer is the handoff of an offer to the target Flow.
func fixOffer(handoff string, offer reply, change map[string]any) map[string]any {
	o := map[string]any{}
	for _, k := range []string{"offer_id", "source_repo_id", "target_repo_id", "base_sha", "head_sha", "bundle_sha256"} {
		o[k] = offer.str(k)
	}
	maps.Copy(o, change)
	return map[string]any{"handoff_id": handoff, "kind": "PEER_INTAKE_KIND_FIX_OFFER", "title": "Fix for " + handoff, "summary": "Reviewed at fort A.", "revision_offer": o}
}

// handOver takes a new fix from the source into quarantine at the target, and
// submits it. Its handoff ID is name.
func (f *twoForts) handOver(name string) (head string, offer, imported reply) {
	f.Helper()
	head = f.commit("fix-"+name, f.base, name)[0]
	f.push(f.sourceCombine, "fix-"+name)
	offer = f.want("offer", f.offer(head, nil), http.StatusCreated, "")
	imported = f.want("import", f.importInto(offer, f.download(offer)), http.StatusCreated, "")
	f.want("submission", f.submit(peerA, f.fixes, fixOffer(name, offer, nil)), http.StatusCreated, "")
	return head, offer, imported
}

func (f *twoForts) acceptFix(handoff, importID string) reply {
	f.Helper()
	return f.decide("dev", f.fixes, handoff, "accept", map[string]any{"import_id": importID})
}

// hidden checks that nobody can get at a commit of the source in the target.
func (f *twoForts) hidden(when, commit string) {
	f.Helper()
	for _, who := range []string{"reader", "root"} {
		for _, path := range []string{"/commits/" + commit, "/compare?base=main&head=" + commit} {
			if r := f.combine(f.targetCombine, who, "GET", "/repos/app"+path, nil); r.status != http.StatusNotFound {
				f.Errorf("%s: GET %s as %s = %d %s", when, path, who, r.status, r.raw)
			}
		}
		if out, err := f.fetch(who, commit); err == nil || !strings.Contains(out, "not our ref") {
			f.Errorf("%s: fetch by its ID as %s: %v %s", when, who, err, out)
		}
		// It is the commit that is missing, not the right to read.
		if out, err := f.fetch(who, f.base); err != nil || out != f.base {
			f.Errorf("%s: fetch of the base as %s: %v %s", when, who, err, out)
		}
	}
}

// branches returns the branches of the target Combine and their tips.
func (f *twoForts) branches() map[string]string {
	f.Helper()
	return f.refs(filepath.Join(f.targetCombine.DataDir, "repos", "app.git"))
}

func (f *twoForts) refs(dir string) map[string]string {
	f.Helper()
	out := map[string]string{}
	for line := range strings.Lines(f.git(dir, "for-each-ref", "--format=%(refname) %(objectname)")) {
		name, tip, _ := strings.Cut(strings.TrimSpace(line), " ")
		out[strings.TrimPrefix(name, "refs/heads/")] = tip
	}
	return out
}

func (f *twoForts) wantRefs(what string, got map[string]string, want map[string]string) {
	f.Helper()
	if !maps.Equal(got, want) {
		f.Errorf("%s has %v, want %v", what, got, want)
	}
}

// vouch answers as the Combine of fort X, which confirms whatever it was told to.
func (f *twoForts) vouch(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := f.vouched[strings.TrimPrefix(r.URL.Path, "/api/v1/revision-offers/")]
	if o == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(o)
}

// An issue crosses once, however often and whenever it is sent, and is only a
// record until someone of the target decides. The peer sees nothing but its receipt.
func TestTwoForts_IssueIntake(t *testing.T) {
	f := newTwoForts(t)
	path := "/v1/instances/" + f.board + "/peer-intake"
	issue := map[string]any{"handoff_id": "issue-1", "kind": "PEER_INTAKE_KIND_ISSUE", "title": "Export fails", "severity": "critical", "source_ref": "A-17",
		"summary": "Reproducer:\n\tflow export --all\nIt stops after 100 items."}

	// The login of one fort is worth nothing at the other.
	for _, x := range [][2]*harness.Env{{f.sourceFlow, f.targetFlow}, {f.targetFlow, f.sourceFlow}} {
		if r := f.send("POST", x[1].Daemon.BaseURL()+path, flowToken(x[0], peerA), issue); r.status != http.StatusUnauthorized {
			t.Errorf("with a token of the other fort: %d %s", r.status, r.raw)
		}
	}

	first := f.want("submission", f.submit(peerA, f.board, issue), http.StatusCreated, "")
	f.onlyReceipt(first)
	f.targetFlow.Daemon.Restart(t)
	again := f.want("replay after a restart", f.submit(peerA, f.board, issue), http.StatusOK, "")
	if first.str("state") != "PEER_INTAKE_STATE_PENDING_ACCEPTANCE" || !maps.Equal(first.body, again.body) {
		t.Errorf("replay = %s, first %s", again.raw, first.raw)
	}
	changed := maps.Clone(issue)
	changed["summary"] = "Something else."
	f.want("another payload", f.submit(peerA, f.board, changed), http.StatusConflict, "idempotency_conflict")
	f.quiet("submitted")
	if got := f.fromPeers(f.board); len(got) != 0 {
		t.Fatalf("items before the decision: %v", got)
	}

	// Nor has the peer any other right.
	f.want("receipt of another peer", f.flow("peer-c", "GET", path+"/issue-1", nil), http.StatusNotFound, "not_found")
	local := f.locals[0]
	for _, x := range [][2]string{
		{"GET", "/v1/instances/" + f.board}, {"GET", "/v1/instances/" + f.board + "/items"}, {"POST", "/v1/instances/" + f.board + "/items"},
		{"GET", "/v1/instances/" + f.board + "/peer-intakes"}, {"POST", "/v1/instances/" + f.board + "/peer-intakes/" + f.intake(f.board, "issue-1").str("intake_id") + "/accept"},
		{"GET", "/v1/items/" + local}, {"PATCH", "/v1/items/" + local}, {"POST", "/v1/items/" + local + "/transition"}, {"POST", "/v1/items/" + local + "/approve"},
	} {
		body := map[string]any{"title": "x", "transition_id": "trn_df_review"}
		switch {
		case x[0] == "GET":
			body = nil
		case strings.HasSuffix(x[1], "/items"), x[0] == "PATCH":
			delete(body, "transition_id")
		case strings.HasSuffix(x[1], "/transition"):
			delete(body, "title")
		default:
			body = map[string]any{}
		}
		var r reply
		if body == nil {
			r = f.flow(peerA, x[0], x[1], nil)
		} else {
			r = f.flow(peerA, x[0], x[1], body)
		}
		if r.status != http.StatusForbidden {
			t.Errorf("%s %s as the peer = %d %s, want 403", x[0], x[1], r.status, r.raw)
		}
	}

	// Accepting makes one item, which waits for someone to start it.
	accepted := f.want("accept", f.decide("dev", f.board, "issue-1", "accept", map[string]any{}), http.StatusOK, "")
	item := accepted.obj("work_item").str("id")
	if s := accepted.obj("intake").str("source_fort_id"); s != "fort_a" || accepted.obj("work_item").str("priority") != "normal" {
		t.Errorf("accepted = %s", accepted.raw)
	}
	if r := f.want("accept again", f.decide("dev", f.board, "issue-1", "accept", map[string]any{}), http.StatusOK, ""); r.obj("work_item").str("id") != item {
		t.Errorf("accepted again = %s", r.raw)
	}
	f.want("decline after the accept", f.decide("dev", f.board, "issue-1", "decline", map[string]any{}), http.StatusConflict, "already_decided")
	f.targetFlow.Daemon.Restart(t)
	f.want("replay after the accept", f.submit(peerA, f.board, issue), http.StatusOK, "")
	f.quiet("accepted")
	if got := f.fromPeers(f.board); !slices.Equal(got, []string{item}) {
		t.Fatalf("items = %v, want %s", got, item)
	}

	// What happens to the item shows as a coarse state only.
	secret := "customer-4711"
	f.want("internal fields", f.flow("dev", "PATCH", "/v1/items/"+item, map[string]any{"assigned_agent_id": "agent-" + secret,
		"fields_patch": map[string]any{"note": secret}}), http.StatusOK, "")
	if r := f.receipt(peerA, f.board, "issue-1"); r.str("state") != "PEER_INTAKE_STATE_ACCEPTED" || bytes.Contains(r.raw, []byte(secret)) || bytes.Contains(r.raw, []byte(item)) {
		t.Errorf("receipt = %s", r.raw)
	}
	f.want("close", f.flow("dev", "POST", "/v1/items/"+item+"/transition", map[string]any{"transition_id": "trn_df_triage_close", "reason": secret}), http.StatusOK, "")
	if r := f.receipt(peerA, f.board, "issue-1"); r.str("state") != "PEER_INTAKE_STATE_RESOLVED" || r.str("public_note") != "" || bytes.Contains(r.raw, []byte(secret)) {
		t.Errorf("receipt = %s", r.raw)
	}

	// Only what is written for the peer reaches it.
	issue["handoff_id"] = "issue-2"
	f.want("submission", f.submit(peerA, f.board, issue), http.StatusCreated, "")
	f.want("decline", f.decide("dev", f.board, "issue-2", "decline", map[string]any{"public_note": "Known, fixed in the next release."}), http.StatusOK, "")
	if r := f.receipt(peerA, f.board, "issue-2"); r.str("state") != "PEER_INTAKE_STATE_DECLINED" || r.str("public_note") != "Known, fixed in the next release." {
		t.Errorf("receipt = %s", r.raw)
	}

	// A peer that lost its rights doesn't even get a stored receipt.
	refused := func(what string) {
		t.Helper()
		f.want("replay "+what, f.submit(peerA, f.board, issue), http.StatusForbidden, "permission_denied")
		f.want("receipt "+what, f.flow(peerA, "GET", path+"/issue-2", nil), http.StatusForbidden, "permission_denied")
	}
	f.allowPeers("peer-c", "peer-x")
	refused("without the capability")
	f.allowPeers(peerA, "peer-c", "peer-x")
	f.want("replay with the capability back", f.submit(peerA, f.board, issue), http.StatusOK, "")
	f.want("unlist", f.flow("dev", "PATCH", "/v1/instances/"+f.board, map[string]any{"integration_configs": configs(peers([3]string{"peer-c", "fort_c", "x"}))}), http.StatusOK, "")
	refused("without an entry")
}

// Whatever arrives at the same moment, there is one intake, one decision and at
// most one item.
func TestTwoForts_IntakeRaces(t *testing.T) {
	f := newTwoForts(t)
	base := f.targetFlow.Daemon.BaseURL() + "/v1/instances/" + f.board
	peer, dev := flowToken(f.targetFlow, peerA), flowToken(f.targetFlow, "dev")
	at := func(calls ...func() (reply, error)) []int {
		t.Helper()
		got, errs := make([]int, len(calls)), make([]error, len(calls))
		var wg sync.WaitGroup
		begin := make(chan struct{})
		for i, c := range calls {
			wg.Go(func() {
				<-begin
				r, err := c()
				got[i], errs[i] = r.status, err
			})
		}
		close(begin)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		return got
	}
	count := func(got []int, status int) int {
		return len(slices.DeleteFunc(slices.Clone(got), func(s int) bool { return s != status }))
	}
	items, outcomes := 0, map[string]int{}
	for round := range 6 {
		handoff := fmt.Sprintf("race-%d", round)
		body := map[string]any{"handoff_id": handoff, "kind": "PEER_INTAKE_KIND_ISSUE", "title": handoff}
		submit := func() (reply, error) { return trySend("POST", base+"/peer-intake", peer, body) }
		if got := at(slices.Repeat([]func() (reply, error){submit}, 8)...); count(got, 201) != 1 || count(got, 200) != 7 {
			t.Fatalf("submissions: %v", got)
		}
		id := f.intake(f.board, handoff).str("intake_id")
		decide := func(what string) func() (reply, error) {
			return func() (reply, error) {
				return trySend("POST", base+"/peer-intakes/"+id+"/"+what, dev, map[string]any{})
			}
		}
		var calls []func() (reply, error)
		for i := range 12 {
			calls = append(calls, []func() (reply, error){decide("accept"), decide("decline"), submit}[(i+round)%3])
		}
		got := at(calls...)
		var accepts, declines, replays []int
		for i, s := range got {
			switch (i + round) % 3 {
			case 0:
				accepts = append(accepts, s)
			case 1:
				declines = append(declines, s)
			default:
				replays = append(replays, s)
			}
		}
		won, lost, state := accepts, declines, "PEER_INTAKE_STATE_ACCEPTED"
		if count(accepts, 200) == 0 {
			won, lost, state = declines, accepts, "PEER_INTAKE_STATE_DECLINED"
		} else {
			items++
		}
		outcomes[state]++
		if count(won, 200) != 4 || count(lost, 409) != 4 || count(replays, 200) != 4 {
			t.Fatalf("round %d: accepts %v, declines %v, replays %v", round, accepts, declines, replays)
		}
		if r := f.receipt(peerA, f.board, handoff); r.str("state") != state {
			t.Fatalf("round %d: receipt %s, want %s", round, r.raw, state)
		}
		if n := len(f.fromPeers(f.board)); n != items {
			t.Fatalf("round %d: %d items, want %d", round, n, items)
		}
	}
	t.Log("outcomes:", outcomes)
	f.targetFlow.Daemon.Restart(t)
	f.quiet("after the races")
}

// A reviewed fix crosses as exactly its commits. Accepting it, showing it and
// publishing it are three decisions of the target, and each is for that revision.
func TestTwoForts_FixCrossesToReviewAndPublication(t *testing.T) {
	f := newTwoForts(t)
	offer := f.want("offer", f.offer(f.head, nil), http.StatusCreated, "")
	f.want("submission", f.submit(peerA, f.fixes, fixOffer("fix-1", offer, nil)), http.StatusCreated, "")
	f.want("accept before the import", f.acceptFix("fix-1", "rim_none"), http.StatusUnprocessableEntity, "import_not_found")

	// The fetcher gets the two commits and can't read the repository.
	bundle := f.download(offer)
	for _, path := range []string{"/api/v1/repos/app", "/api/v1/repos/app/branches", "/api/v1/repos/app/commits/" + f.head} {
		if r := f.asFetcher(fetcherB, "GET", path); r.status != http.StatusForbidden {
			t.Errorf("GET %s of the source = %d %s, want 403", path, r.status, r.raw)
		}
	}
	if r := f.asFetcher(fetcherB, "GET", "/app.git/info/refs?service=git-upload-pack"); r.status != http.StatusNotFound {
		t.Errorf("refs of the source = %d %s", r.status, r.raw)
	}
	clone, file := t.TempDir(), filepath.Join(t.TempDir(), "fix.bundle")
	if err := os.WriteFile(file, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	f.git(clone, "init", "-q")
	f.git(clone, "fetch", "-q", f.work, f.base)
	before := strings.Fields(f.git(clone, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)"))
	if refs := strings.Split(f.git(clone, "bundle", "list-heads", file), "\n"); len(refs) != 1 || !strings.HasPrefix(refs[0], f.head+" ") {
		t.Errorf("refs in the bundle: %v", refs)
	}
	f.git(clone, "bundle", "unbundle", file)
	var crossed []string
	for _, id := range strings.Fields(f.git(clone, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")) {
		if !slices.Contains(before, id) {
			crossed = append(crossed, id)
		}
	}
	var objects []string // of the range, by the source
	for line := range strings.Lines(f.git(f.work, "rev-list", "--objects", f.base+".."+f.head)) {
		objects = append(objects, strings.Fields(line)[0])
	}
	slices.Sort(objects)
	if slices.Sort(crossed); !slices.Equal(crossed, objects) {
		t.Errorf("objects that crossed: %v, want %v", crossed, objects)
	}
	if got, want := f.git(clone, "rev-list", "--reverse", "--parents", f.base+".."+f.head), f.chain[0]+" "+f.base+"\n"+f.chain[1]+" "+f.chain[0]; got != want {
		t.Errorf("history that crossed:\n%s\nwant\n%s", got, want)
	}

	// 1. Import and accept. Nobody sees the code yet.
	imported := f.want("import", f.importInto(offer, bundle), http.StatusCreated, "")
	importID := imported.str("import_id")
	if imported.str("status") != quarantined {
		t.Fatalf("import = %s", imported.raw)
	}
	f.hidden("imported", f.head)
	if r := f.flow(peerA, "POST", "/v1/instances/"+f.fixes+"/peer-intakes/"+f.intake(f.fixes, "fix-1").str("intake_id")+"/accept", map[string]any{"import_id": importID}); r.status != http.StatusForbidden {
		t.Errorf("accept by the peer = %d %s", r.status, r.raw)
	}
	accepted := f.want("accept", f.acceptFix("fix-1", importID), http.StatusOK, "")
	item, binding := accepted.obj("work_item").str("id"), accepted.obj("intake").obj("revision_binding")
	for _, k := range []string{"import_id", "offer_id", "source_fort_id", "source_repo_id", "target_fort_id", "target_repo_id", "peer_principal", "base_sha", "head_sha", "head_tree_sha", "bundle_sha256", "quarantine_ref"} {
		if binding.str(k) == "" || binding.str(k) != imported.str(k) {
			t.Errorf("binding has %s %q, the import %q", k, binding.str(k), imported.str(k))
		}
	}
	if sender := accepted.obj("intake").str("sender_principal"); sender != "id-"+peerA || binding.str("peer_principal") != fetcherB || binding.str("head_sha") != f.head {
		t.Errorf("sender %q, binding %v", sender, binding.body)
	}
	f.at("accepted", item, "local_review")
	f.targetFlow.Daemon.Restart(t)
	f.targetCombine.Restart(t)
	if r := f.want("accept again", f.acceptFix("fix-1", importID), http.StatusOK, ""); r.obj("work_item").str("id") != item {
		t.Errorf("accepted again = %s", r.raw)
	}
	f.want("accept with another import", f.acceptFix("fix-1", "rim_other"), http.StatusConflict, "already_decided")
	f.hidden("accepted", f.head)
	f.wantRefs("the target", f.branches(), map[string]string{"main": f.base})
	f.quiet("accepted")

	// 2. Show it. Until then nobody can be asked to approve it.
	f.want("gate before the promotion", f.move(item, "gate"), http.StatusConflict, "revision_mismatch")
	f.want("promotion by Flow", f.promote("flow", importID, "review/fix-1", f.head), http.StatusForbidden, "PERMISSION_DENIED")
	f.want("promotion to the trunk", f.promote("promoter", importID, "main", f.head), http.StatusForbidden, "TRUNK_FORBIDDEN")
	f.hidden("after refused promotions", f.head)
	if r := f.want("promotion", f.promote("promoter", importID, "review/fix-1", f.head), http.StatusOK, ""); r.obj("receipt").str("status") != promotedAs {
		t.Errorf("promotion = %s", r.raw)
	}
	if tip, err := f.fetch("reader", "review/fix-1"); err != nil || tip != f.head {
		t.Errorf("the review branch is at %s, %v", tip, err)
	}
	f.at("promoted", item, "local_review")
	review := map[string]string{"main": f.base, "review/fix-1": f.head}
	f.wantRefs("the target", f.branches(), review)

	// 3. Approve exactly this revision.
	f.want("into the gate", f.move(item, "gate"), http.StatusOK, "")
	gate := f.want("gate", f.flow("lead", "GET", "/v1/items/"+item+"/gate", nil), http.StatusOK, "").obj("subject")
	details := map[string]string{}
	list, _ := gate.body["details"].([]any)
	for _, d := range list {
		m, _ := d.(map[string]any)
		details[fmt.Sprint(m["key"])] = fmt.Sprint(m["value"])
	}
	if gate.str("kind") != "peer-revision" || gate.str("ref") != f.head || len(details) != 12 {
		t.Fatalf("subject = %s", gate.raw)
	}
	for k, v := range details {
		if v != binding.str(k) {
			t.Errorf("the approver sees %s %q, the binding has %q", k, v, binding.str(k))
		}
	}
	approve := func(who, digest string) reply {
		t.Helper()
		return f.flow(who, "POST", "/v1/items/"+item+"/approve", map[string]any{"subject_digest": digest})
	}
	unpublished := func(what string, r reply, status int) {
		t.Helper()
		if r.status != status {
			t.Errorf("%s = %d %s, want %d", what, r.status, r.raw, status)
		}
		f.at(what, item, "publish_gate")
		if n := f.upstream.Pushes(); n != 0 {
			t.Fatalf("%s: %d pushes to the upstream", what, n)
		}
	}
	if r := f.move(item, "publish"); r.status < 400 {
		t.Errorf("out of the gate without an approval = %d %s", r.status, r.raw)
	}
	unpublished("approval without the role", approve("dev", gate.str("digest")), http.StatusForbidden)
	unpublished("approval of something else", approve("lead", strings.Repeat("0", 64)), http.StatusConflict)

	// Someone moves the branch after the review.
	extra := f.commit("tampered", f.head, "extra")[0]
	f.push(f.targetCombine, extra+":refs/heads/review/fix-1")
	r := approve("lead", gate.str("digest"))
	unpublished("approval of a moved branch", r, http.StatusConflict)
	f.want("approval of a moved branch", r, http.StatusConflict, "revision_mismatch")
	f.push(f.targetCombine, f.head+":refs/heads/review/fix-1")

	f.want("approval", approve("lead", gate.str("digest")), http.StatusOK, "")
	f.at("approved", item, "published")
	f.wantRefs("the upstream", f.refs(f.upstream.Dir), review)
	f.wantRefs("the target", f.branches(), review)
	for what, commit := range f.secrets {
		for where, dir := range map[string]string{"upstream": f.upstream.Dir, "target": filepath.Join(f.targetCombine.DataDir, "repos", "app.git")} {
			if _, err := gitIn(dir, "cat-file", "-e", commit); err == nil {
				t.Errorf("the %s has the %s", where, what)
			}
		}
	}
	if r := f.receipt(peerA, f.fixes, "fix-1"); r.str("state") != "PEER_INTAKE_STATE_RESOLVED" || bytes.Contains(r.raw, []byte(item)) || bytes.Contains(r.raw, []byte(importID)) {
		t.Errorf("receipt = %s", r.raw)
	}
	f.quiet("published")
}

// A fix that is sent back or queued again never gets a worker, and an approval is
// never for more than one visit to the gate. No field of the item leads into the trunk.
func TestTwoForts_FixReworkAndTrunk(t *testing.T) {
	f := newTwoForts(t)
	head, _, imported := f.handOver("rework")
	item := f.want("accept", f.acceptFix("rework", imported.str("import_id")), http.StatusOK, "").obj("work_item").str("id")
	f.want("promotion", f.promote("promoter", imported.str("import_id"), "review/rework", head), http.StatusOK, "")

	f.want("rework", f.move(item, "rework"), http.StatusOK, "")
	if r := f.flow("dev", "POST", "/v1/items/"+item+"/worker/restart", map[string]any{}); r.status < 400 {
		t.Errorf("worker restart = %d %s", r.status, r.raw)
	}
	f.quiet("sent back")
	f.want("requeue", f.move(item, "requeue"), http.StatusOK, "")
	f.targetFlow.Daemon.Restart(t)
	f.quiet("queued again")
	f.at("queued again", item, "triage")

	for _, tr := range []string{"start", "review", "gate"} {
		f.want(tr, f.move(item, tr), http.StatusOK, "")
	}
	digest := func() string {
		t.Helper()
		return f.want("gate", f.flow("lead", "GET", "/v1/items/"+item+"/gate", nil), http.StatusOK, "").obj("subject").str("digest")
	}
	f.want("rejection", f.flow("lead", "POST", "/v1/items/"+item+"/reject", map[string]any{"comment": "no"}), http.StatusOK, "")
	f.at("rejected", item, "in_progress")
	f.quiet("rejected")
	f.want("review", f.move(item, "review"), http.StatusOK, "")

	// The binding is for one revision: new commits don't get in under it.
	next := f.commit("next", head, "next")[0]
	f.push(f.targetCombine, next+":refs/heads/review/rework")
	f.want("gate with new commits", f.move(item, "gate"), http.StatusConflict, "revision_mismatch")
	f.push(f.targetCombine, head+":refs/heads/review/rework")
	f.want("gate", f.move(item, "gate"), http.StatusOK, "")

	for _, target := range []string{"main", "refs/heads/main"} {
		f.want("fields", f.flow("dev", "PATCH", "/v1/items/"+item, map[string]any{"fields_patch": map[string]any{"upstream_branch": target}}), http.StatusOK, "")
		f.want("publication into "+target, f.flow("lead", "POST", "/v1/items/"+item+"/approve", map[string]any{"subject_digest": digest()}), http.StatusConflict, "revision_mismatch")
		f.at("publication into "+target, item, "publish_gate")
	}
	f.wantRefs("the upstream", f.refs(f.upstream.Dir), map[string]string{"main": f.base})

	// It was only the field.
	f.want("fields", f.flow("dev", "PATCH", "/v1/items/"+item, map[string]any{"fields_patch": map[string]any{"upstream_branch": ""}}), http.StatusOK, "")
	f.want("publication", f.flow("lead", "POST", "/v1/items/"+item+"/approve", map[string]any{"subject_digest": digest()}), http.StatusOK, "")
	refs := map[string]string{"main": f.base, "review/rework": head}
	f.wantRefs("the upstream", f.refs(f.upstream.Dir), refs)
	f.wantRefs("the target", f.branches(), refs)
}

// managed makes an instance of the target publish under a policy.
func (f *twoForts) managed(inst string) {
	f.Helper()
	f.want("merge policy", f.flow("dev", "PUT", "/v1/instances/"+inst+"/merge-policy", map[string]any{"merge_policy": "MERGE_POLICY_LEAD_APPROVES", "expected_revision": "0"}), http.StatusOK, "")
	f.want("publication policy", f.flow("dev", "PUT", "/v1/instances/"+inst+"/publication-policy", map[string]any{
		"expected_revision": "0", "approval_mode": "PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE", "publish_grant_id": "grant-1", "publish_grant_revision": "2",
		"target": map[string]any{"provider": "github", "upstream_repo_id": "gh-900", "upstream_base_ref": "main", "publishing_account_id": "a1", "visibility": "private"}}), http.StatusOK, "")
}

// Under a publication policy and with an empty upstream, the approval of a fix is
// still only for its review branch: it never starts the default branch. Everything
// else of this fort still can, also what began as an issue of a peer.
func TestTwoForts_FixNeverStartsTheDefaultBranch(t *testing.T) {
	f := newTwoForts(t)
	f.targetFlow.Hive.SetTeams(harness.HiveTeam{ID: "team-eng", Slug: "eng"})
	plain := f.instance(f.fixTemplate("plain", map[string]any{"subject": nil}), "plain")
	f.managed(f.fixes)
	f.managed(plain)
	empty := func() {
		t.Helper()
		for name := range f.refs(f.upstream.Dir) {
			f.git(f.upstream.Dir, "update-ref", "-d", "refs/heads/"+name)
		}
		f.wantRefs("the emptied upstream", f.refs(f.upstream.Dir), map[string]string{})
	}
	empty()

	head, _, imported := f.handOver("first")
	item := f.want("accept", f.acceptFix("first", imported.str("import_id")), http.StatusOK, "").obj("work_item").str("id")
	f.want("promotion", f.promote("promoter", imported.str("import_id"), "review/first", head), http.StatusOK, "")
	f.want("title", f.flow("dev", "PATCH", "/v1/items/"+item, map[string]any{"fields_patch": map[string]any{"pr_title": "Fix the parser"}}), http.StatusOK, "")
	f.want("gate", f.move(item, "gate"), http.StatusOK, "")
	digest := f.want("gate", f.flow("lead", "GET", "/v1/items/"+item+"/gate", nil), http.StatusOK, "").obj("subject").str("digest")
	state := func() string {
		t.Helper()
		out := ""
		for _, path := range []string{"", "/approvals", "/history"} {
			r := f.flow("dev", "GET", "/v1/items/"+item+path, nil)
			if r.status != http.StatusOK {
				t.Fatalf("GET %q = %d %s", path, r.status, r.raw)
			}
			out += string(r.raw) + "\n"
		}
		return out
	}
	refused := func(what string, pushes int) {
		t.Helper()
		before := state()
		for _, commit := range []string{head, f.base} {
			f.want(what, f.flow("lead", "POST", "/v1/items/"+item+"/approve", map[string]any{"subject_digest": digest, "first_commit": commit,
				"fields_patch": map[string]any{"note": "x"}}), http.StatusConflict, "revision_mismatch")
		}
		if after := state(); after != before {
			t.Errorf("%s changed the item:\n%s\nbefore:\n%s", what, after, before)
		}
		f.at(what, item, "publish_gate")
		f.wantRefs("the upstream", f.refs(f.upstream.Dir), map[string]string{})
		if got, prs := f.forge.calls(); len(got) != pushes || prs != 0 {
			t.Fatalf("%s: pushes %+v, %d pull requests", what, got, prs)
		}
	}
	refused("first_commit", 0)
	if r := f.flow("dev", "GET", "/v1/items/"+item+"/approvals", nil); strings.TrimSpace(string(r.raw)) != "[]" {
		t.Errorf("approvals = %s", r.raw)
	}

	// Nor when a normal publication is tried again after its push got lost.
	approve := map[string]any{"subject_digest": digest}
	f.forge.mu.Lock()
	f.forge.lose = true
	f.forge.mu.Unlock()
	if r := f.flow("lead", "POST", "/v1/items/"+item+"/approve", approve); r.status < 400 {
		t.Fatalf("approval with a lost push = %d %s", r.status, r.raw)
	}
	refused("first_commit after a lost push", 1)
	f.want("approval", f.flow("lead", "POST", "/v1/items/"+item+"/approve", approve), http.StatusOK, "")
	f.at("approved", item, "published")
	f.wantRefs("the upstream", f.refs(f.upstream.Dir), map[string]string{"review/first": head})
	pushes, prs := f.forge.calls()
	if len(pushes) != 2 || prs != 1 {
		t.Fatalf("pushes %+v, %d pull requests", pushes, prs)
	}
	for _, p := range pushes {
		if p.CreateDefaultBranch || p.SourceBranch != "review/first" || p.Context.Target.BaseRef != "review/first" || p.Context.Target.ExpectedHeadSHA != head {
			t.Errorf("push = %+v", p)
		}
	}

	// An item of this fort, and an issue of the peer, which has no revision.
	fields := map[string]any{"combine_repo": "app", "combine_branch": "main", "pr_title": "Start"}
	local := f.want("local item", f.flow("dev", "POST", "/v1/instances/"+plain+"/items", map[string]any{"title": "Local", "fields": fields}), http.StatusCreated, "").str("id")
	eventually(f.T, "the local item starts", func() bool { return f.step(local) == "in_progress" })
	f.want("submission", f.submit(peerA, plain, map[string]any{"handoff_id": "issue", "kind": "PEER_INTAKE_KIND_ISSUE", "title": "Export fails"}), http.StatusCreated, "")
	issue := f.want("accept", f.decide("dev", plain, "issue", "accept", map[string]any{}), http.StatusOK, "").obj("work_item").str("id")
	f.want("fields", f.flow("dev", "PATCH", "/v1/items/"+issue, map[string]any{"fields_patch": fields}), http.StatusOK, "")
	f.want("start", f.move(issue, "start"), http.StatusOK, "")
	for what, id := range map[string]string{"the local item": local, "the issue": issue} {
		empty()
		for _, tr := range []string{"review", "gate"} {
			f.want(tr+" of "+what, f.move(id, tr), http.StatusOK, "")
		}
		f.want("first commit of "+what, f.flow("lead", "POST", "/v1/items/"+id+"/approve", map[string]any{"first_commit": f.base}), http.StatusOK, "")
		f.at("first commit of "+what, id, "published")
		f.wantRefs("the upstream", f.refs(f.upstream.Dir), map[string]string{"main": f.base})
	}
}

// Anything but the offered revision, from the fort that offered it, to the fort it
// was offered to, stops before there is an item.
func TestTwoForts_RefusedFixes(t *testing.T) {
	f := newTwoForts(t)

	// Combine showed the code before Flow accepted it.
	head, _, imported := f.handOver("early")
	f.want("promotion", f.promote("promoter", imported.str("import_id"), "review/early", head), http.StatusOK, "")
	f.want("accept after the promotion", f.acceptFix("early", imported.str("import_id")), http.StatusUnprocessableEntity, "import_not_quarantined")

	// The offer in the submission has to be the imported one, in every field.
	_, offer, imported := f.handOver("bound")
	otherHead, _, other := f.handOver("other")
	for field, value := range map[string]string{
		"offer_id": "rof_other", "source_repo_id": "repo-other", "target_repo_id": "repo-other", "base_sha": f.chain[0], "head_sha": otherHead, "bundle_sha256": strings.Repeat("a", 64),
	} {
		handoff := "changed-" + field
		f.want("submission", f.submit(peerA, f.fixes, fixOffer(handoff, offer, map[string]any{field: value})), http.StatusCreated, "")
		if r := f.want(handoff, f.acceptFix(handoff, imported.str("import_id")), http.StatusUnprocessableEntity, "import_mismatch"); !slices.Equal(r.wrong(), []string{field}) {
			t.Errorf("%s: refused for %v", handoff, r.wrong())
		}
	}
	if r := f.want("import of another offer", f.acceptFix("bound", other.str("import_id")), http.StatusUnprocessableEntity, "import_mismatch"); !slices.Equal(r.wrong(), []string{"bundle_sha256", "head_sha", "offer_id"}) {
		t.Errorf("import of another offer: refused for %v", r.wrong())
	}

	// Another peer can't hand over the fix, and who fetches is checked by itself.
	f.want("submission by another peer", f.submit("peer-c", f.fixes, fixOffer("stolen", offer, nil)), http.StatusCreated, "")
	if r := f.want("fix of another fort", f.acceptFix("stolen", imported.str("import_id")), http.StatusUnprocessableEntity, "import_mismatch"); !slices.Equal(r.wrong(), []string{"peer_principal", "source_fort_id"}) {
		t.Errorf("fix of another fort: refused for %v", r.wrong())
	}
	list := func(fetcher string) {
		t.Helper()
		f.want("list of peers", f.flow("dev", "PATCH", "/v1/instances/"+f.fixes, map[string]any{"integration_configs": configs(peers(
			[3]string{peerA, "fort_a", fetcher}, [3]string{peerX, "fort_x", fetcherB}))}), http.StatusOK, "")
	}
	for _, fetcher := range []string{"id-" + peerA, "someone-else"} {
		list(fetcher)
		if r := f.want("fetched by "+fetcher, f.acceptFix("bound", imported.str("import_id")), http.StatusUnprocessableEntity, "import_mismatch"); !slices.Equal(r.wrong(), []string{"peer_principal"}) {
			t.Errorf("fetched by %s: refused for %v", fetcher, r.wrong())
		}
	}
	list(fetcherB)

	// The source takes the offer back after the download, or made it to someone else.
	revoked := f.commit("fix-revoked", f.base, "revoked")[0]
	f.push(f.sourceCombine, "fix-revoked")
	gone := f.want("offer", f.offer(revoked, nil), http.StatusCreated, "")
	bundle := f.download(gone)
	f.want("submission", f.submit(peerA, f.fixes, fixOffer("revoked", gone, nil)), http.StatusCreated, "")
	f.want("revocation", f.combine(f.sourceCombine, "offerer", "POST", "/revision-offers/"+gone.str("offer_id")+"/revoke", map[string]any{}), http.StatusOK, "")
	f.want("import after the revocation", f.importInto(gone, bundle), http.StatusGone, "OFFER_REVOKED")
	toC := f.want("offer to fort C", f.offer(revoked, map[string]any{"idempotency_key": "c", "target_fort_id": "fort_c", "peer_principal": "combine-fort-c"}), http.StatusCreated, "")
	f.want("download of an offer to fort C", f.asFetcher(fetcherB, "GET", "/api/v1/revision-offers/"+toC.str("offer_id")+"/bundle"), http.StatusNotFound, "OFFER_NOT_FOUND")
	f.want("import of an offer to fort C", f.importInto(toC, bundle), http.StatusNotFound, "OFFER_NOT_FOUND")

	// The honest source doesn't offer a merge, and a source that vouches for bad
	// bundles doesn't get them in.
	f.want("offer of a merge", f.offer(f.secrets["merge"], nil), http.StatusUnprocessableEntity, "NON_LINEAR_HISTORY")
	raw := func(header, revs string) []byte {
		t.Helper()
		cmd := exec.Command("git", "pack-objects", "--revs", "--stdout", "-q", "--thin")
		cmd.Dir, cmd.Stdin = f.work, strings.NewReader(revs)
		pack, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return append([]byte("# v2 git bundle\n"+header+"\n"), pack...)
	}
	const ref = " refs/workfort/offer\n"
	first, sibling, merge := f.git(f.work, "rev-parse", f.base+"~"), f.secrets["private sibling"], f.secrets["merge"]
	not := "\n^" + f.base + "\n"
	for i, c := range []struct {
		name   string
		bundle []byte
		head   string
		code   string
	}{
		{"an extra ref", raw("-"+f.base+"\n"+f.head+ref+f.head+" refs/heads/main\n", f.head+not), f.head, "EXTRA_REFS"},
		{"objects of a private branch", raw("-"+f.base+"\n"+f.head+ref, f.head+"\n"+sibling+not), f.head, "UNEXPECTED_OBJECTS"},
		{"older history", raw("-"+first+"\n"+f.head+ref, f.head+"\n^"+first+"\n"), f.head, "UNEXPECTED_PREREQUISITE"},
		{"all history", raw(f.head+ref, f.head+"\n"), f.head, "UNEXPECTED_PREREQUISITE"},
		{"a second parent", raw("-"+f.base+"\n"+merge+ref, merge+not), merge, "NON_LINEAR_HISTORY"},
	} {
		o := maps.Clone(offer.body)
		delete(o, "idempotency_key")
		size := any(len(c.bundle))
		if _, text := o["bundle_size_bytes"].(string); text {
			size = fmt.Sprint(len(c.bundle))
		}
		maps.Copy(o, map[string]any{"offer_id": fmt.Sprintf("rof_x%d", i), "source_fort_id": "fort_x", "head_sha": c.head, "bundle_sha256": sha256Hex(c.bundle), "bundle_size_bytes": size})
		f.mu.Lock()
		f.vouched[fmt.Sprint(o["offer_id"])] = o
		f.mu.Unlock()
		f.want("submission", f.submit(peerX, f.fixes, fixOffer(fmt.Sprintf("bad-%d", i), reply{body: o}, nil)), http.StatusCreated, "")
		f.want("import with "+c.name, f.importInto(reply{body: o}, c.bundle), http.StatusUnprocessableEntity, c.code)
	}

	// Flow has nothing to accept for what Combine refused.
	for _, handoff := range []string{"revoked", "bad-0", "bad-4"} {
		f.want("accept of "+handoff, f.acceptFix(handoff, "rim_none"), http.StatusUnprocessableEntity, "import_not_found")
		if s := f.intake(f.fixes, handoff).str("state"); s != "PEER_INTAKE_STATE_PENDING_ACCEPTANCE" {
			t.Errorf("%s is %s", handoff, s)
		}
	}
	if r := f.combine(f.targetCombine, "importer", "GET", "/repos/app/revision-imports", nil); len(r.body["imports"].([]any)) != 3 {
		t.Errorf("imports = %s, want the three good ones", r.raw)
	}

	// A workflow without a gate that is really for the revision takes no fix.
	boards := map[string]string{"the everyday board": f.board}
	for name, approval := range map[string]map[string]any{
		"a gate for nothing exact": {"subject": nil}, "a gate for something else": {"subject": map[string]any{"kind": "other", "ref": "{{field.sha}}"}}, "a gate without a role": {"approver_role_id": ""},
	} {
		boards[name] = f.instance(f.fixTemplate(name, approval), name)
	}
	for name, inst := range boards {
		f.want("submission", f.submit(peerA, inst, fixOffer("nogate", offer, nil)), http.StatusCreated, "")
		f.want("fix on "+name, f.decide("dev", inst, "nogate", "accept", map[string]any{"import_id": imported.str("import_id")}), http.StatusUnprocessableEntity, "template_unsupported")
		if got := f.fromPeers(inst); len(got) != 0 {
			t.Errorf("%s has %v", name, got)
		}
	}

	if got := f.fromPeers(f.fixes); len(got) != 0 {
		t.Fatalf("items after refusals only: %v", got)
	}
	f.quiet("refused")
	f.wantRefs("the target", f.branches(), map[string]string{"main": f.base, "review/early": head})
	f.wantRefs("the upstream", f.refs(f.upstream.Dir), map[string]string{"main": f.base})
	f.hidden("refused", f.head)

	// The same offer goes through once nothing is wrong with it.
	f.want("accept", f.acceptFix("bound", imported.str("import_id")), http.StatusOK, "")
}
