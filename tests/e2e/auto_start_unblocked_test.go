// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
			"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "notify_channel": "waiting-chan", "auto_start": mode}}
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
			"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "notify_channel": "sweep-chan", "auto_start": mode}}}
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
		// The sweep takes one item after the other: triage, then parked.
		eventually(t, "worker of the swept triage item", func() bool { return running(triage) })
		eventually(t, "post about the swept triage item", func() bool { return posted(triage) == 1 })
		eventually(t, "worker of the swept parked item", func() bool { return running(parked) })
		eventually(t, "post about the swept parked item", func() bool { return posted(parked) == 1 })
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

// TestAutoStart_NeedsNoWorker unblocks an umbrella item, a no_worker item and an
// ordinary one, in both modes and in the sweep of a restarted daemon: only the
// ordinary one starts. Closing it in progress removes its worker.
func TestAutoStart_NeedsNoWorker(t *testing.T) {
	for name, tc := range map[string]struct {
		mode  any
		sweep bool
	}{"true": {true, false}, "unblocked": {"unblocked", false}, "sweep": {"unblocked", true}} {
		t.Run(name, func(t *testing.T) {
			nexus := newStatefulNexus("")
			srv := httptest.NewServer(nexus)
			t.Cleanup(srv.Close)
			env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL))
			t.Cleanup(func() { env.Cleanup(t) })
			c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

			type created struct {
				ID string `json:"id"`
			}
			configs := func(mode any) []map[string]any {
				return []map[string]any{{"adapter_type": "runtime", "config": map[string]any{
					"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "auto_start": mode, "max_parallel": 9,
					"worker_identity": "flow-worker"}}}
			}
			mode := tc.mode
			if tc.sweep {
				mode = false // nothing reacts to the closed blocker
			}
			var proto, inst created
			expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
				"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "proto"}, &proto)
			expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
				"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "main", "integration_configs": configs(mode)}, &inst)
			create := func(instID string, in map[string]any) string {
				t.Helper()
				in["title"] = "x"
				var out created
				expect(t, c, http.StatusCreated, "POST", "/v1/instances/"+instID+"/items", in, &out)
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
			closeItem := func(status int, id, transition, reason string) {
				t.Helper()
				expect(t, c, status, "POST", "/v1/items/"+id+"/transition", map[string]any{"transition_id": transition, "reason": reason}, nil)
			}

			blocker := create(proto.ID, map[string]any{})
			// Created first, so they are first in line.
			umbrella := create(inst.ID, map[string]any{"depends_on": []string{blocker}, "tags": []string{"umbrella"}})
			noWorker := create(inst.ID, map[string]any{"depends_on": []string{blocker}, "fields": map[string]any{"no_worker": true}})
			ordinary := create(inst.ID, map[string]any{"depends_on": []string{blocker}})
			closeItem(http.StatusOK, blocker, "trn_df_triage_close", "released")
			if tc.sweep {
				expect(t, c, http.StatusOK, "PATCH", "/v1/instances/"+inst.ID, map[string]any{"integration_configs": configs(tc.mode)}, nil)
				env.Daemon.Restart(t)
			}

			eventually(t, "worker of the ordinary item", func() bool {
				vms, _, _ := nexus.snapshot()
				return vms["worker-"+strings.ReplaceAll(ordinary, "_", "-")] == "running"
			})
			for _, id := range []string{umbrella, noWorker} {
				if s := step(id); s != "stp_df_triage" {
					t.Errorf("%s at %s", id, s)
				}
			}
			if _, _, n := nexus.snapshot(); n != 1 {
				t.Errorf("VMs created = %d, want 1", n)
			}

			// The item has no branch, let alone commits.
			closeItem(http.StatusBadRequest, ordinary, "trn_df_progress_close", "")
			closeItem(http.StatusOK, ordinary, "trn_df_progress_close", "superseded")
			eventually(t, "removed worker", func() bool { vms, _, _ := nexus.snapshot(); return len(vms) == 0 })
			closeItem(http.StatusOK, umbrella, "trn_df_triage_close", "all done")
			for _, id := range []string{umbrella, ordinary} {
				if s := step(id); s != "stp_df_done" {
					t.Errorf("%s at %s", id, s)
				}
			}
		})
	}
}

// TestItems_DependsOn sets dependencies through REST and the CLI, with
// depends_on and with the fields key people take for it.
func TestItems_DependsOn(t *testing.T) {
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
	jwt := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), jwt)

	type link struct {
		Adapter string `json:"adapter"`
		Type    string `json:"service_type"`
		ID      string `json:"external_id"`
	}
	type body struct {
		ID        string         `json:"id"`
		Title     string         `json:"title"`
		Step      string         `json:"current_step_id"`
		Fields    map[string]any `json:"fields"`
		Links     []link         `json:"external_links"`
		BlockedBy []string       `json:"blocked_by"`
		Warnings  []string       `json:"warnings"`
	}
	var inst body
	// auto_start true starts every ready item at once, so an item that shows
	// up before its links would start too early.
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "waiting",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{
			"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "auto_start": true, "max_parallel": 9}}}}, &inst)
	var proto body
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "proto"}, &proto)
	create := func(inst string, status int, in map[string]any) (out body) {
		t.Helper()
		fields := map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"}
		if more, ok := in["fields"].(map[string]any); ok {
			maps.Copy(fields, more)
		}
		in["title"], in["fields"] = "x", fields
		expect(t, c, status, "POST", "/v1/instances/"+inst+"/items", in, &out)
		return out
	}
	patch := func(id string, status int, in map[string]any) (out body) {
		t.Helper()
		expect(t, c, status, "PATCH", "/v1/items/"+id, in, &out)
		return out
	}
	get := func(id string) (out body) {
		t.Helper()
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+id, nil, &out)
		return out
	}
	dependsOn := func(b body, ids ...string) bool {
		var have []string
		for _, l := range b.Links {
			if l.Adapter == "flow" && l.Type == "blocked_by" {
				have = append(have, l.ID)
			}
		}
		slices.Sort(have)
		slices.Sort(ids)
		_, stored := b.Fields["depends_on"]
		return slices.Equal(have, ids) && !stored
	}
	b1, b2 := create(proto.ID, http.StatusCreated, map[string]any{}).ID, create(proto.ID, http.StatusCreated, map[string]any{}).ID

	// The CLI does what REST does.
	dir := t.TempDir()
	tok := filepath.Join(dir, "tok")
	if err := os.WriteFile(tok, []byte(jwt), 0o600); err != nil {
		t.Fatal(err)
	}
	flow := func(wantCode int, args ...string) (string, string) {
		t.Helper()
		code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
			[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tok}, args...)
		if code != wantCode {
			t.Fatalf("flow %v exited %d: %s%s", args, code, out, errOut)
		}
		return out, errOut
	}
	const fields = `{"combine_repo":"app","combine_branch":"feat/w","base_branch":"master"}`
	out, _ := flow(0, "items", "create", inst.ID, "--title", "cli", "--fields", fields, "--depends-on", b1+","+b2, "--json")
	var cli body
	if err := json.Unmarshal([]byte(out), &cli); err != nil || !dependsOn(cli, b1, b2) {
		t.Fatalf("cli create = %s, %v", out, err)
	}
	if out, _ = flow(0, "items", "get", cli.ID); !strings.Contains(out, "Depends on: "+b1+" (x, stp_df_triage)") || !strings.Contains(out, "Depends on: "+b2+" (") {
		t.Errorf("cli get = %s", out)
	}
	flow(0, "items", "update", cli.ID, "--no-depends-on", b1)
	if got := get(cli.ID); !dependsOn(got, b2) {
		t.Errorf("after --no-depends-on: %+v", got)
	}
	if _, errOut := flow(0, "items", "update", cli.ID, "--fields-patch", `{"depends_on":"`+b1+`"}`); !strings.Contains(errOut, "warning: fields.depends_on is not stored") {
		t.Errorf("stderr = %q", errOut)
	}
	if got := get(cli.ID); !dependsOn(got, b1, b2) {
		t.Errorf("after --fields-patch: %+v", got)
	}
	flow(1, "items", "update", cli.ID, "--depends-on", "wi_missing")

	rest := create(inst.ID, http.StatusCreated, map[string]any{"depends_on": []string{b1, b2}})
	inFields := create(inst.ID, http.StatusCreated, map[string]any{"fields": map[string]any{"depends_on": []string{b1, b2}}})
	if !dependsOn(rest, b1, b2) || rest.Warnings != nil || !dependsOn(inFields, b1, b2) || len(inFields.Warnings) != 1 {
		t.Errorf("created %+v and %+v", rest, inFields)
	}
	// The blockers know what they block.
	if got := get(b1); !slices.Contains(got.Links, link{"flow", "blocks", rest.ID}) {
		t.Errorf("links of the blocker = %+v", got.Links)
	}

	// What can't be linked changes nothing.
	for _, bad := range []map[string]any{
		{"depends_on": []string{"wi_missing"}}, {"fields": map[string]any{"depends_on": "wi_missing"}}, {"fields": map[string]any{"depends_on": 7}},
	} {
		create(inst.ID, http.StatusUnprocessableEntity, bad)
	}
	for _, bad := range []map[string]any{
		{"depends_on": []string{"wi_missing"}},
		{"depends_on": []string{rest.ID}},
		{"depends_on": []string{b1}, "remove_depends_on": []string{b1}},
		{"remove_depends_on": []string{cli.ID}},
		{"fields_patch": map[string]any{"depends_on": map[string]any{}}},
	} {
		bad["title"] = "changed"
		patch(rest.ID, http.StatusUnprocessableEntity, bad)
	}
	patch(b1, http.StatusUnprocessableEntity, map[string]any{"title": "changed", "depends_on": []string{rest.ID}}) // a cycle
	if got := get(rest.ID); got.Title != "x" || !dependsOn(got, b1, b2) {
		t.Errorf("after refused changes: %+v", got)
	}
	if got := get(b1); got.Title != "x" {
		t.Errorf("blocker = %+v", got)
	}
	if got := patch(rest.ID, http.StatusOK, map[string]any{"fields": map[string]any{
		"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master", "depends_on": b1}}); !dependsOn(got, b1, b2) || len(got.Warnings) != 1 {
		t.Errorf("after fields: %+v", got)
	}
	var listed []body
	expect(t, c, http.StatusOK, "GET", "/v1/instances/"+inst.ID+"/items", nil, &listed)
	if len(listed) != 3 {
		t.Errorf("%d items, want the 3 created ones", len(listed))
	}

	// Only when both are done do the items start.
	waiting := []string{cli.ID, rest.ID, inFields.ID}
	closeItem := func(id string) {
		t.Helper()
		expect(t, c, http.StatusOK, "POST", "/v1/items/"+id+"/transition", map[string]any{"transition_id": "trn_df_triage_close", "reason": "released"}, nil)
	}
	closeItem(b1)
	ready := create(inst.ID, http.StatusCreated, map[string]any{})
	eventually(t, "start of the item without dependencies", func() bool { return get(ready.ID).Step == "stp_df_in_progress" })
	for _, id := range waiting {
		if got := get(id); got.Step != "stp_df_triage" || !slices.Equal(got.BlockedBy, []string{b2}) {
			t.Errorf("after the first blocker: %+v", got)
		}
	}
	closeItem(b2)
	eventually(t, "start of the unblocked items", func() bool {
		return !slices.ContainsFunc(waiting, func(id string) bool { return get(id).Step != "stp_df_in_progress" })
	})
}
