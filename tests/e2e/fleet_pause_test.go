// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestFleetPause_TeamStopHoldsToolVMAndStarts: an immediate pause of a team in Hive,
// which the instance names by its slug, holds the worker's VMs and lets nothing start. A
// hold on the worker and the pause end independently. After both, the same attempt goes
// on in its workspace.
func TestFleetPause_TeamStopHoldsToolVMAndStarts(t *testing.T) {
	e := newToolEnv(t)
	e.hive.SetTeams(harness.HiveTeam{ID: "tm_eng", Slug: "team-eng"}, harness.HiveTeam{ID: "tm_other", Slug: "other"})
	item, attempt := e.start(t)
	a := e.call(t, e.worker, http.StatusCreated, item, attempt)
	if got := e.exec(t, a.VMID, a.Token, "put", "work.txt"); got != http.StatusOK {
		t.Fatalf("write to the workspace = %d", got)
	}
	toolVM := func(what string, held bool) {
		t.Helper()
		eventually(t, what, func() (ok bool) {
			e.nexus.read(func() {
				v := e.nexus.vms[a.VMID]
				ok = v != nil && v.held == held && (v.state == "stopped") == held
			})
			return ok
		})
	}
	stop := map[string]any{"paused": true, "mode": "AGENT_PAUSE_MODE_IMMEDIATE", "reason": "e2e"}

	e.hive.SetPause(nil, map[string]map[string]any{"tm_eng": stop, "tm_other": stop})
	toolVM("the pause to hold the tool VM", true)
	if got := e.exec(t, a.VMID, a.Token); got != http.StatusUnauthorized {
		t.Errorf("exec while paused = %d, want 401", got)
	}
	e.call(t, e.worker, http.StatusConflict, item, attempt)

	var hold struct {
		ID         string `json:"hold_id"`
		Generation uint32 `json:"generation"`
	}
	expect(t, e.dev, http.StatusCreated, "POST", "/v1/holds", map[string]any{"target_kind": "worker", "target_id": "wkr_" + item, "reason": "e2e"}, &hold)
	var waiting struct {
		ID string `json:"id"`
	}
	expect(t, e.dev, http.StatusCreated, "POST", "/v1/instances/"+e.inst+"/items", map[string]any{
		"title": "waits", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"},
	}, &waiting)
	moveItem(t, e.dev, waiting.ID, "trn_df_start")
	eventually(t, "the start to be held", func() bool {
		var w workerInfo
		expect(t, e.dev, http.StatusOK, "GET", "/v1/items/"+waiting.ID+"/worker", nil, &w)
		return w.State == "held"
	})

	// The team is resumed: the other item starts, and the held worker stays held.
	e.hive.SetPause(nil, map[string]map[string]any{"tm_other": stop})
	e.attempt(t, waiting.ID, 1)
	eventually(t, "the pause's hold to end", func() bool { return e.audited(t, "worker_pause_released") == 1 })
	toolVM("the tool VM to stay held", true)

	expect(t, e.dev, http.StatusOK, "POST", "/v1/holds/"+hold.ID+"/release", map[string]any{"generation": hold.Generation}, nil)
	toolVM("the release of the tool VM", false)
	b := e.call(t, e.worker, http.StatusCreated, item, attempt)
	if got := e.exec(t, b.VMID, b.Token, "get", "work.txt"); b.VMID != a.VMID || got != http.StatusOK {
		t.Errorf("after the resume: VM %s, read of the earlier file = %d; want VM %s with its workspace", b.VMID, got, a.VMID)
	}
}
