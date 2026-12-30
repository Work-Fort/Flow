// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

var deployT0 = time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)

// addDeploy adds an item to the ops board that got to step at the given hour.
func (f *eventsFixture) addDeploy(t *testing.T, id, step string, hour int, fields map[string]string) {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateWorkItem(t.Context(), &domain.WorkItem{
		ID: id, InstanceID: handoffOps, Title: "Deploy " + id, CurrentStepID: step, Fields: raw, CreatedAt: deployT0,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordTransition(t.Context(), &domain.TransitionHistory{
		ID: "th_" + id, WorkItemID: id, FromStepID: "stp_df_triage", ToStepID: step, TransitionID: "trn_df_triage_close",
		TriggeredBy: "ops", Timestamp: deployT0.Add(time.Duration(hour) * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
}

func deployFields(tag string) map[string]string {
	return map[string]string{"service": "example", "repo": "org/pub", "tag": tag}
}

// supersededRefs are v0.183.0 to v0.185.1, with a migration in each release
// but the last.
func supersededRefs() map[string]map[string]string {
	files := func(names ...string) map[string]string {
		m := map[string]string{}
		for _, n := range names {
			m[sqliteMigrations+n] = "CREATE TABLE a (id TEXT);"
		}
		return m
	}
	return map[string]map[string]string{
		"v0.182.0": files(),
		"v0.183.0": files("079.sql"),
		"v0.183.1": files("079.sql", "080.sql"),
		"v0.184.0": files("079.sql", "080.sql", "081.sql"),
		"v0.185.0": files("079.sql", "080.sql", "081.sql", "082.sql"),
		"v0.185.1": files("079.sql", "080.sql", "081.sql", "082.sql"),
	}
}

const sinceDeployed = "new database migrations since v0.183.0: `080.sql` (sqlite: additive), `081.sql` (sqlite: additive), `082.sql` (sqlite: additive)"

func TestReleaseRules_HandoffComparesWithLastDeployed(t *testing.T) {
	f := newHandoffFixture(t, `{}`)
	f.feed.refs = supersededRefs()
	f.addDeploy(t, "wi_old", "stp_df_done", 1, deployFields("v0.182.0"))
	f.addDeploy(t, "wi_last", "stp_df_done", 2, deployFields("v0.183.0"))
	f.addDeploy(t, "wi_open", "stp_df_triage", 3, deployFields("v0.185.0"))
	before := len(f.deployItems(t))
	f.feed.add(readyRelease("v0.185.1"))
	f.pollAndWait(t)
	if got := len(f.deployItems(t)); got != before+1 {
		t.Fatalf("deploy items = %d, want %d", got, before+1)
	}
	posts := f.noticesTo("infrastructure")
	if len(posts) != 1 || !strings.Contains(posts[0].Content, "Operational changes: "+sinceDeployed+"\n") {
		t.Errorf("handoff posts = %+v", posts)
	}
}

func TestReleaseRules_CoordinationComparesWithLastDeployed(t *testing.T) {
	f := newHandoffFixture(t, `{"github_pr_merge_sha":"`+mergeSHA+`","deploy_rollout":"downtime"}`)
	f.feed.refs = supersededRefs()
	f.addDeploy(t, "wi_last", "stp_df_done", 1, deployFields("v0.183.0"))
	f.feed.add(readyRelease("v0.185.1"))
	f.pollAndWait(t)
	for _, n := range f.noticesTo("pub") {
		if strings.Contains(n.Content, "Coordinate it") {
			if !strings.Contains(n.Content, "Operational changes: "+sinceDeployed+"\n") {
				t.Errorf("notice = %q", n.Content)
			}
			return
		}
	}
	t.Fatal("no coordination notice")
}

func TestDeployedTags(t *testing.T) {
	f := newHandoffFixture(t, `{}`)
	inst, err := f.store.GetInstance(t.Context(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(inst.Rules, func(r domain.InstanceRule) bool { return r.Key == "deploy-handoff" })
	job := &ruleJob{rule: inst.Rules[i], scope: map[string]any{"repo": "org/pub", "tag": "v9.0.0", "service": "example"}}
	check := func(want string) {
		t.Helper()
		got, err := f.svc.deployedTags(t.Context(), inst, job)
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("deployed = %v, %v; want %s", got, err, want)
		}
	}
	check("")

	f.addDeploy(t, "wi_a", "stp_df_done", 5, deployFields("v1.0.0"))
	f.addDeploy(t, "wi_b", "stp_df_done", 3, deployFields("v2.0.0"))
	f.addDeploy(t, "wi_repo", "stp_df_done", 2, map[string]string{"repo": "Org/Pub", "tag": "v3.0.0"})
	f.addDeploy(t, "wi_service", "stp_df_done", 1, map[string]string{"service": "example", "tag": "v4.0.0"})
	f.addDeploy(t, "wi_not_done", "stp_df_in_progress", 9, deployFields("v5.0.0"))
	f.addDeploy(t, "wi_no_tag", "stp_df_done", 9, map[string]string{"service": "example", "repo": "org/pub"})
	f.addDeploy(t, "wi_neither", "stp_df_done", 9, map[string]string{"tag": "v5.0.0"})
	f.addDeploy(t, "wi_other_repo", "stp_df_done", 9, map[string]string{"service": "example", "repo": "org/other", "tag": "v5.0.0"})
	f.addDeploy(t, "wi_other_service", "stp_df_done", 9, map[string]string{"service": "witness", "repo": "org/pub", "tag": "v5.0.0"})
	const want = "v1.0.0 v2.0.0 v3.0.0 v4.0.0"
	check(want)

	// Editing an old deploy item doesn't make it the latest one.
	old, err := f.store.GetWorkItem(t.Context(), "wi_service")
	if err != nil {
		t.Fatal(err)
	}
	old.Description = "note"
	if err := f.store.UpdateWorkItem(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	check(want)

	// A field that uses deploy_changes doesn't wait for itself.
	job.scope["event"] = map[string]any{}
	job.ev.Trigger = domain.TriggerReleaseReady
	create := *job.rule.Do[0].CreateItem
	create.Fields = map[string]string{"repo": "{{repo}}", "service": "example{{deploy_changes}}{{event.deploy_changes}}"}
	job.rule.Do = []domain.RuleAction{{CreateItem: &create}}
	f.svc.addDeployChanges(t.Context(), inst, job)
	check(want)

	// Boards that don't take the instance's items are not read.
	ops, err := f.store.GetInstance(t.Context(), handoffOps)
	if err != nil {
		t.Fatal(err)
	}
	ops.AcceptsItemsFrom = []string{}
	if err := f.store.UpdateInstance(t.Context(), ops); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestBaselineRelease(t *testing.T) {
	tags := []string{"v1.0.0", "v1.1.0", "v1.2.0-rc.1", "v1.2.0", "v1.3.0", "witness-v1.0.0"}
	for name, tc := range map[string]struct {
		deployed []string
		want     string
	}{
		"none deployed":        {nil, "v1.1.0"},
		"latest completed":     {[]string{"v1.0.0", "v1.1.0"}, "v1.0.0"},
		"deployed pre-release": {[]string{"v1.2.0-rc.1"}, "v1.2.0-rc.1"},
		"skips unusable tags":  {[]string{"latest", "v0.9.0", "v1.3.0", "v1.2.0", "witness-v1.0.0", "v1.0.0"}, "v1.0.0"},
		"only unusable tags":   {[]string{"latest", "v0.9.0", "v1.2.0"}, "v1.1.0"},
	} {
		if got, err := baselineRelease(tags, tc.deployed, "v1.2.0"); err != nil || got != tc.want {
			t.Errorf("%s: baseline = %q, %v; want %q", name, got, err, tc.want)
		}
	}
	if _, err := baselineRelease(tags, nil, "vnext"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("vnext: err = %v", err)
	}
}
