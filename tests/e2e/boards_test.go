// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestBoards checks the progress of GET /v1/boards as items move, and that a
// caller sees only the boards of projects whose work items they may read.
func TestBoards(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	token := func(name string) string { return env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil) }
	kaz := harness.NewClient(env.Daemon.BaseURL(), token("kazw"))
	reader := harness.NewClient(env.Daemon.BaseURL(), token("reader"))

	create := func(path string, body map[string]any) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		expect(t, kaz, http.StatusCreated, "POST", path, body, &out)
		return out.ID
	}
	instances := map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		project := create("/v1/projects", map[string]any{"name": name, "channel_name": "#" + name})
		instances[name] = create("/v1/instances", map[string]any{
			"template_id": "tpl_builtin_human_action", "team_id": "tm_1", "name": name + " board", "project_id": project,
		})
	}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "alpha", "principals": []string{"reader"}, "capabilities": []string{"work_item:read"}},
	}}, nil)

	for _, transition := range []string{"", "trn_ha_complete", "trn_ha_decline"} {
		item := create("/v1/instances/"+instances["alpha"]+"/items", map[string]any{"title": "item " + transition})
		if transition != "" {
			expect(t, kaz, http.StatusOK, "POST", "/v1/items/"+item+"/transition", map[string]any{"transition_id": transition}, nil)
		}
	}

	// An open item of beta blocks one of alpha: kaz sees which, the reader of
	// alpha only that something does.
	blocked := create("/v1/instances/"+instances["alpha"]+"/items", map[string]any{"title": "waits"})
	blocker := create("/v1/instances/"+instances["beta"]+"/items", map[string]any{"title": "secret plan"})
	expect(t, kaz, http.StatusOK, "POST", "/v1/items/"+blocked+"/links", map[string]any{
		"adapter": "flow", "service_type": "blocked_by", "external_id": blocker,
	}, nil)
	for _, c := range []struct {
		client   *harness.Client
		blockers int
		hidden   bool
	}{{kaz, 1, false}, {reader, 0, true}} {
		var boards []struct {
			Overview struct {
				Blocked []struct {
					ID       string `json:"id"`
					Blockers []struct {
						ID    string `json:"id"`
						Title string `json:"title"`
					} `json:"blockers"`
					HiddenBlocker bool `json:"hidden_blocker"`
				} `json:"blocked"`
			} `json:"overview"`
		}
		expect(t, c.client, http.StatusOK, "GET", "/v1/boards?instance_id="+instances["alpha"], nil, &boards)
		if len(boards) != 1 || len(boards[0].Overview.Blocked) != 1 {
			t.Fatalf("boards = %+v, want one blocked item", boards)
		}
		b := boards[0].Overview.Blocked[0]
		if b.ID != blocked || len(b.Blockers) != c.blockers || b.HiddenBlocker != c.hidden {
			t.Errorf("blocked = %+v, want %d blockers, hidden %v", b, c.blockers, c.hidden)
		}
		if c.blockers == 1 && (b.Blockers[0].ID != blocker || b.Blockers[0].Title != "secret plan") {
			t.Errorf("blocker = %+v", b.Blockers[0])
		}
	}

	type board struct {
		InstanceID  string `json:"instance_id"`
		Name        string `json:"name"`
		ProjectName string `json:"project_name"`
		Done        int    `json:"done"`
		Total       int    `json:"total"`
		Excluded    int    `json:"excluded"`
	}
	want := board{instances["alpha"], "alpha board", "alpha", 1, 3, 1}
	var got []board
	expect(t, reader, http.StatusOK, "GET", "/v1/boards", nil, &got)
	if len(got) != 1 || got[0] != want {
		t.Errorf("reader's boards = %+v, want only %+v", got, want)
	}
	got = nil
	expect(t, reader, http.StatusOK, "GET", "/v1/boards?instance_id="+instances["beta"], nil, &got)
	if len(got) != 0 {
		t.Errorf("reader sees beta: %+v", got)
	}
	got = nil
	expect(t, kaz, http.StatusOK, "GET", "/v1/boards", nil, &got)
	if len(got) != 2 {
		t.Errorf("admin's boards = %+v, want 2", got)
	}
}
