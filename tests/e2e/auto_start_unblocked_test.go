// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestAutoStart_Unblocked closes blockers in one instance and checks what
// happens to the items they block in another one, whose auto_start is
// "unblocked": the triage item starts, the parked one gets a worker, the one in
// review stays, and a ready item that nothing blocked is left alone.
func TestAutoStart_Unblocked(t *testing.T) {
	nexus := newStatefulNexus("")
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	type created struct {
		ID string `json:"id"`
	}
	instance := func(status int, name string, configs ...map[string]any) string {
		t.Helper()
		var out created
		expect(t, c, status, "POST", "/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": name, "integration_configs": configs}, &out)
		return out.ID
	}
	runtime := func(mode any) map[string]any {
		return map[string]any{"adapter_type": "runtime", "config": map[string]any{
			"master_drive": "m", "secrets_drive": "s", "notify_channel": "waiting-chan", "auto_start": mode}}
	}
	instance(http.StatusUnprocessableEntity, "bad", runtime("sometimes"))
	proto, waiting := instance(http.StatusCreated, "proto"), instance(http.StatusCreated, "waiting", runtime("unblocked"))
	item := func(inst, title string, blockers ...string) string {
		t.Helper()
		var out created
		expect(t, c, http.StatusCreated, "POST", "/v1/instances/"+inst+"/items", map[string]any{
			"title": title, "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"}}, &out)
		for _, b := range blockers {
			expect(t, c, http.StatusOK, "POST", "/v1/items/"+out.ID+"/links", map[string]any{
				"adapter": "flow", "service_type": "blocked_by", "external_id": b}, nil)
		}
		return out.ID
	}
	type itemBody struct {
		Step      string         `json:"current_step_id"`
		Fields    map[string]any `json:"fields"`
		BlockedBy []string       `json:"blocked_by"`
	}
	get := func(id string) itemBody {
		t.Helper()
		var out itemBody
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+id, nil, &out)
		return out
	}
	running := func(id string) bool {
		vms, _, _ := nexus.snapshot()
		return vms["worker-"+strings.ReplaceAll(id, "_", "-")] == "running"
	}
	inspect := func(id string) (out struct {
		State    string   `json:"state"`
		Blockers []string `json:"waiting_for_blockers"`
	}) {
		t.Helper()
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+id+"/worker", nil, &out)
		return out
	}

	b1, b2 := item(proto, "First"), item(proto, "Second")
	triage, parked, review := item(waiting, "Triage", b1, b2), item(waiting, "Parked", b1, b2), item(waiting, "Review", b1, b2)
	ready := item(waiting, "Ready")

	// The parked item's worker is stopped while it waits.
	for _, id := range []string{parked, review} {
		moveItem(t, c, id, "trn_df_start")
		eventually(t, "worker of "+id, func() bool { return running(id) && inspect(id).State == "running" })
	}
	moveItem(t, c, review, "trn_df_review")
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+parked+"/worker/stop", map[string]any{}, nil)
	eventually(t, "removed workers", func() bool { vms, _, _ := nexus.snapshot(); return len(vms) == 0 })
	if got := inspect(parked); !slices.Equal(got.Blockers, []string{b1, b2}) && !slices.Equal(got.Blockers, []string{b2, b1}) {
		t.Errorf("inspect = %+v", got)
	}

	moveClose := func(id string) {
		t.Helper()
		expect(t, c, http.StatusOK, "POST", "/v1/items/"+id+"/transition", map[string]any{"transition_id": "trn_df_triage_close", "reason": "released"}, nil)
	}
	moveClose(b1)
	if got := get(triage); got.Step != "stp_df_triage" || !slices.Equal(got.BlockedBy, []string{b2}) {
		t.Errorf("after the first blocker: %+v", got)
	}
	moveClose(b2)
	eventually(t, "workers of the unblocked items", func() bool { return running(triage) && running(parked) })
	if got := get(triage); got.Step != "stp_df_in_progress" || got.BlockedBy == nil || len(got.BlockedBy) != 0 {
		t.Errorf("triage item = %+v", got)
	}
	if note, _ := get(parked).Fields["unblocked_by"].(string); !strings.HasPrefix(note, b2+" (Second) is done") {
		t.Errorf("unblocked_by = %q", note)
	}
	posted := func(parts ...string) int {
		n := 0
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "waiting-chan" && !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(m.Body, p) }) {
				n++
			}
		}
		return n
	}
	eventually(t, "posts", func() bool {
		return posted("▶️ started "+triage, b2) == 1 && posted("▶️ started "+parked, b2) == 1 &&
			posted("🔓", review, "is unblocked and waits for review") == 1
	})
	if s := get(review).Step; s != "stp_df_local_review" {
		t.Errorf("review item at %s", s)
	}
	if s := get(ready).Step; s != "stp_df_triage" {
		t.Errorf("item without blockers at %s", s)
	}
	if _, _, n := nexus.snapshot(); n != 4 {
		t.Errorf("VMs created = %d, want 4", n)
	}
}

// TestAutoStart_UnblockedSweep closes blockers while nothing reacts to it (auto
// start is off), and checks that a restarted daemon starts what was missed,
// once.
func TestAutoStart_UnblockedSweep(t *testing.T) {
	nexus := newStatefulNexus("")
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	type created struct {
		ID string `json:"id"`
	}
	configs := func(mode any) []map[string]any {
		return []map[string]any{{"adapter_type": "runtime", "config": map[string]any{
			"master_drive": "m", "secrets_drive": "s", "notify_channel": "sweep-chan", "auto_start": mode}}}
	}
	var inst, proto created
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "proto"}, &proto)
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "sweep", "integration_configs": configs(false)}, &inst)
	item := func(instID, title string, blockers ...string) string {
		t.Helper()
		var out created
		expect(t, c, http.StatusCreated, "POST", "/v1/instances/"+instID+"/items", map[string]any{
			"title": title, "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"}}, &out)
		for _, b := range blockers {
			expect(t, c, http.StatusOK, "POST", "/v1/items/"+out.ID+"/links", map[string]any{
				"adapter": "flow", "service_type": "blocked_by", "external_id": b}, nil)
		}
		return out.ID
	}
	step := func(id string) string {
		t.Helper()
		var out struct {
			Step string `json:"current_step_id"`
		}
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+id, nil, &out)
		return out.Step
	}
	running := func(id string) bool {
		vms, _, _ := nexus.snapshot()
		return vms["worker-"+strings.ReplaceAll(id, "_", "-")] == "running"
	}

	done, open := item(proto.ID, "Done blocker"), item(proto.ID, "Open blocker")
	triage, parked := item(inst.ID, "Triage", done), item(inst.ID, "Parked", done)
	blocked, unlinked := item(inst.ID, "Blocked", done, open), item(inst.ID, "Unlinked")
	moveItem(t, c, parked, "trn_df_start")
	eventually(t, "worker of the parked item", func() bool { return running(parked) })
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+parked+"/worker/stop", map[string]any{}, nil)
	eventually(t, "removed worker", func() bool { vms, _, _ := nexus.snapshot(); return len(vms) == 0 })
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+done+"/transition", map[string]any{"transition_id": "trn_df_triage_close", "reason": "released"}, nil)
	expect(t, c, http.StatusOK, "PATCH", "/v1/instances/"+inst.ID, map[string]any{"integration_configs": configs("unblocked")}, nil)
	if s := step(triage); s != "stp_df_triage" || running(parked) {
		t.Fatalf("started before the restart: triage item at %s, parked running = %v", s, running(parked))
	}

	posted := func(id string) int {
		n := 0
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "sweep-chan" && strings.Contains(m.Body, "▶️ started "+id) && strings.Contains(m.Body, done) {
				n++
			}
		}
		return n
	}
	for range 2 { // the second restart finds nothing to start
		env.Daemon.Restart(t)
		eventually(t, "workers and posts of the swept items", func() bool {
			return running(triage) && running(parked) && posted(triage) == 1 && posted(parked) == 1
		})
	}
	if s := step(triage); s != "stp_df_in_progress" {
		t.Errorf("triage item at %s", s)
	}
	for _, id := range []string{blocked, unlinked} {
		if s := step(id); s != "stp_df_triage" {
			t.Errorf("%s at %s", id, s)
		}
	}
	if _, _, n := nexus.snapshot(); n != 3 {
		t.Errorf("VMs created = %d, want 3", n)
	}
}

// TestItems_DependsOnWarning sets a depends_on field through REST and the CLI.
func TestItems_DependsOnWarning(t *testing.T) {
	p := setupPlan(t, "")
	const want = "Flow ignores fields.depends_on; link the item with --adapter flow --type blocked_by"
	type body struct {
		ID       string         `json:"id"`
		Fields   map[string]any `json:"fields"`
		Warnings []string       `json:"warnings"`
	}
	create := func(fields map[string]any) (out body) {
		t.Helper()
		expect(t, p.c, http.StatusCreated, "POST", "/v1/instances/"+p.inst+"/items", map[string]any{"title": "x", "fields": fields}, &out)
		return out
	}
	it := create(map[string]any{"depends_on": "wi_1"})
	if !slices.Equal(it.Warnings, []string{want}) || it.Fields["depends_on"] != "wi_1" {
		t.Errorf("create = %+v", it)
	}
	if plain := create(map[string]any{"a": "b"}); plain.Warnings != nil {
		t.Errorf("warnings without depends_on = %v", plain.Warnings)
	}
	for _, tc := range []struct {
		patch map[string]any
		warn  bool
	}{
		{map[string]any{"fields_patch": map[string]any{"depends_on": []string{"wi_1"}}}, true},
		{map[string]any{"fields": map[string]any{"depends_on": "wi_1"}}, true},
		{map[string]any{"title": "y"}, false},
		{map[string]any{"fields_patch": map[string]any{"depends_on": nil}}, false},
	} {
		var out body
		expect(t, p.c, http.StatusOK, "PATCH", "/v1/items/"+it.ID, tc.patch, &out)
		if (len(out.Warnings) == 1) != tc.warn {
			t.Errorf("%v: warnings = %v", tc.patch, out.Warnings)
		}
	}
	help, err := exec.Command(p.env.Daemon.Binary(), "items", "link", "--help").CombinedOutput()
	if err != nil || !strings.Contains(string(help), "--type blocked_by|blocks|related") {
		t.Errorf("help: %v\n%s", err, help)
	}
}
