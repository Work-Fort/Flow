// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"maps"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// The usage ranges count real work, and only usage:read for all projects opens
// them.
func TestUsageActivity(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	t.Cleanup(func() { env.Cleanup(t) })
	as := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	path := func(start, end time.Time) string {
		q := url.Values{"window_start": {start.Format(time.RFC3339Nano)}, "window_end": {end.Format(time.RFC3339Nano)}}
		return "/v1/usage/activity?" + q.Encode()
	}
	start := time.Now().Add(-time.Hour)
	now := path(start, start.Add(2*time.Hour))
	admin, dev, pylon := as("kazw"), as("dev"), as("svc-pylon")

	expect(t, pylon, http.StatusForbidden, "GET", now, nil, nil) // no policy yet
	expect(t, admin, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "*", "principals": []string{"dev"}, "capabilities": []string{"work_item:read", "work_item:write", "instance:write", "template:write"}},
		map[string]any{"project": "*", "principals": []string{"svc-pylon"}, "capabilities": []string{"usage:read"}},
	}}, nil)

	var tpl, inst, moved, idle struct {
		ID string `json:"id"`
	}
	expect(t, dev, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "usage"}, &tpl)
	expect(t, dev, http.StatusOK, "PATCH", "/v1/templates/"+tpl.ID, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_u_a", "key": "a", "name": "A", "type": "task", "position": 0},
			{"id": "stp_u_b", "key": "b", "name": "B", "type": "task", "position": 1},
		},
		"transitions": []map[string]any{
			{"id": "trn_u_go", "key": "go", "name": "Go", "from_step_id": "stp_u_a", "to_step_id": "stp_u_b"},
			{"id": "trn_u_back", "key": "back", "name": "Back", "from_step_id": "stp_u_b", "to_step_id": "stp_u_a"},
		},
	}, nil)
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances", map[string]any{"template_id": tpl.ID, "team_id": "tm", "name": "usage"}, &inst)
	items := "/v1/instances/" + inst.ID + "/items"
	expect(t, dev, http.StatusCreated, "POST", items, map[string]any{"title": "idle"}, &idle)
	expect(t, dev, http.StatusCreated, "POST", items, map[string]any{"title": "moved"}, &moved)
	for range 3 {
		moveItem(t, dev, moved.ID, "trn_u_go")
		moveItem(t, dev, moved.ID, "trn_u_back")
	}

	check := func(path, created, workedOn, steps string) {
		t.Helper()
		var got map[string]string
		expect(t, pylon, http.StatusOK, "GET", path, nil, &got)
		if want := map[string]string{
			"flow_items_created":   "FLOW_ACTIVITY_BUCKET_" + created,
			"flow_items_worked_on": "FLOW_ACTIVITY_BUCKET_" + workedOn,
			"flow_step_changes":    "FLOW_ACTIVITY_BUCKET_" + steps,
		}; !maps.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	check(now, "ONE_TO_FIVE", "ONE_TO_FIVE", "SIX_TO_TWENTY")
	check(path(start.AddDate(0, 0, -7), start), "ZERO", "ZERO", "ZERO")

	expect(t, admin, http.StatusOK, "GET", now, nil, nil)
	expect(t, dev, http.StatusForbidden, "GET", now, nil, nil)
	expect(t, harness.NewClientNoAuth(env.Daemon.BaseURL()), http.StatusUnauthorized, "GET", now, nil, nil)
	expect(t, pylon, http.StatusBadRequest, "GET", path(start, start), nil, nil)
	expect(t, pylon, http.StatusForbidden, "GET", "/v1/items/"+moved.ID, nil, nil)
}
