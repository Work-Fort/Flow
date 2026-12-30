// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// TestWakeRulesNeedScheduleWrite checks that saving a new or changed rule with
// a wake action takes schedule:write besides instance:write, and that nothing
// else does.
func TestWakeRulesNeedScheduleWrite(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	_ = store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "v"})
	for _, n := range []string{"a", "b"} {
		if err := store.CreateProject(ctx, &domain.Project{ID: "prj_" + n, Name: n, ChannelName: "#" + n, VocabularyID: "voc"}); err != nil {
			t.Fatal(err)
		}
	}
	pol := mustPolicy(t, `{"flow": [
		{"project": "*", "principals": ["editor", "waker", "waker-a"], "capabilities": ["instance:read", "instance:write"]},
		{"project": "*", "principals": ["editor"], "capabilities": ["agent:wake"]},
		{"project": "*", "principals": ["waker"], "capabilities": ["schedule:write"]},
		{"project": "a", "principals": ["waker-a"], "capabilities": ["schedule:write"]}]}`)
	mux, _, _, _, _, err := buildMux(ServerConfig{Evaluators: evaluators.New(), Store: store, Health: NewHealthService(), Policy: pol})
	if err != nil {
		t.Fatal(err)
	}
	do := func(user string, status int, method, path string, body any) string {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-User", user)
		w := httptest.NewRecorder()
		headerIdentity(mux).ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s %s = %d %s, want %d", user, method, path, w.Code, w.Body, status)
		}
		return w.Body.String()
	}
	wake := func(edit obj) obj {
		r := obj{"key": "tell", "on": "item.entered_step", "when": `to_step == "x"`,
			"do": []obj{{"wake": obj{"agent_id": "a", "prompt": "p"}}}}
		for k, v := range edit {
			r[k] = v
		}
		return r
	}
	post := func(text string) obj {
		return obj{"key": "post", "on": "item.created", "do": []obj{{"post": obj{"channel": "c", "text": text}}}}
	}
	rules := func(r ...obj) obj { return obj{"rules": append([]obj{}, r...)} }
	create := func(key, project string, r ...obj) obj {
		return obj{"template_id": workflow.BuiltinDualForgeSDLCTemplateID, "team_id": "t", "name": key, "key": key, "project_id": project, "rules": r}
	}

	// Creating.
	if out := do("editor", 403, "POST", "/v1/instances", create("one", "prj_a", wake(nil))); !strings.Contains(out, "schedule:write") || !strings.Contains(out, "tell") {
		t.Errorf("refusal = %s", out)
	}
	do("waker-a", 403, "POST", "/v1/instances", create("one", "prj_b", wake(nil)))
	do("waker-a", 403, "POST", "/v1/instances", create("one", "", wake(nil)))
	do("editor", 201, "POST", "/v1/instances", create("one", "prj_a", post("x")))

	// Adding, to the instance and to a rule it has.
	const path = "/v1/instances/one"
	do("editor", 403, "PATCH", path, rules(post("x"), wake(nil)))
	do("editor", 200, "PATCH", path, rules(wake(obj{"do": post("x")["do"]})))
	do("editor", 403, "PATCH", path, rules(wake(nil)))
	do("waker-a", 200, "PATCH", path, rules(post("x"), wake(nil)))

	// Changing.
	for name, edit := range map[string]obj{
		"prompt":   {"do": []obj{{"wake": obj{"agent_id": "a", "prompt": "q"}}}},
		"agent_id": {"do": []obj{{"wake": obj{"agent_id": "b", "prompt": "p"}}}},
		"when":     {"when": ""},
		"on":       {"on": "item.left_step"},
		"schedule": {"on": "schedule", "schedule": "0 * * * *", "when": ""},
		"after":    {"on": "item.stale", "after": "2h", "when": ""},
		"cooldown": {"cooldown": "1h"},
		"key":      {"key": "tell2"},
	} {
		t.Run(name, func(t *testing.T) {
			do("editor", 403, "PATCH", path, rules(post("x"), wake(edit)))
			do("waker", 200, "PATCH", path, rules(post("x"), wake(edit)))
			do("waker", 200, "PATCH", path, rules(post("x"), wake(nil)))
		})
	}

	// Everything else stays an ordinary edit.
	do("editor", 200, "PATCH", path, obj{"name": "renamed"})
	do("editor", 200, "PATCH", path, obj{"name": "again", "rules": []obj{wake(nil), post("y")}})
	do("editor", 200, "PATCH", path, rules(wake(nil)))

	// Off is free, on is not.
	off := wake(obj{"disabled": true})
	do("editor", 200, "PATCH", path, rules(off))
	do("editor", 200, "PATCH", path, rules(off, post("z")))
	do("editor", 403, "PATCH", path, rules(wake(nil)))
	do("waker-a", 200, "PATCH", path, rules(wake(nil)))

	// A change that comes with a move needs it on both projects.
	changed := rules(wake(obj{"when": ""}))
	changed["project_id"] = "prj_b"
	do("waker-a", 403, "PATCH", path, changed)
	do("editor", 200, "PATCH", path, obj{"project_id": "prj_b"})
	changed["project_id"] = "prj_a"
	do("waker-a", 403, "PATCH", path, changed)
	do("waker", 200, "PATCH", path, changed)

	// Removing is free, and putting it back is adding.
	do("editor", 200, "PATCH", path, rules())
	do("editor", 403, "PATCH", path, changed)
}
