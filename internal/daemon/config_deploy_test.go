// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

type configDeployFixture struct {
	t      *testing.T
	store  domain.Store
	srv    *http.Server
	tokens map[string]string
}

// newConfigDeployFixture starts a server whose policy gives "writer" the
// normal write capabilities and "ops" those plus policy:operate. With
// withPolicy false no policy is active.
func newConfigDeployFixture(t *testing.T, withPolicy bool) *configDeployFixture {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Key: "sdlc", Name: "sdlc"}); err != nil {
		t.Fatal(err)
	}
	mgr, err := policy.NewManager(ctx, store, nil, []string{"root"})
	if err != nil {
		t.Fatal(err)
	}
	if withPolicy {
		write := []string{"project:read", "project:write", "template:read", "template:write", "instance:read", "instance:write",
			"vocabulary:read", "vocabulary:write", "work_item:read", "work_item:write"}
		offline := policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}
		if _, err := mgr.Replace(ctx, offline, &policy.Policy{Flow: []policy.Rule{
			{Project: "*", Principals: []string{"writer", "ops"}, Capabilities: write},
			{Project: "*", Principals: []string{"ops"}, Capabilities: []string{policy.CapPolicyOperate}},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := ServerConfig{Evaluators: evaluators.New(), Store: store, Health: NewHealthService()}
	if withPolicy {
		cfg.Policy = mgr
	}
	srv, _ := NewServer(cfg)
	f := &configDeployFixture{t: t, store: store, srv: srv, tokens: map[string]string{}}
	for _, user := range []string{"writer", "ops"} {
		plain, id, hash, err := flowauth.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAPIKey(ctx, &domain.APIKey{ID: id, Name: user, Principal: user, KeyHash: hash}); err != nil {
			t.Fatal(err)
		}
		f.tokens[user] = plain
	}
	return f
}

func (f *configDeployFixture) do(user, method, path string, body any, apply bool) *httptest.ResponseRecorder {
	f.t.Helper()
	var r *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	} else {
		r = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.tokens[user])
	if apply {
		req.Header.Set(ConfigApplyHeader, "true")
	}
	rr := httptest.NewRecorder()
	f.srv.Handler.ServeHTTP(rr, req)
	return rr
}

func (f *configDeployFixture) want(rr *httptest.ResponseRecorder, code int, what string) {
	f.t.Helper()
	if rr.Code != code {
		f.t.Errorf("%s = %d, want %d: %s", what, rr.Code, code, rr.Body)
	}
}

func TestConfigDeploy_HandEditsOfDeployedObjectsNeedOperate(t *testing.T) {
	f := newConfigDeployFixture(t, true)
	type obj struct {
		kind   string
		create string
		body   map[string]any
		patch  map[string]any
	}
	objs := []obj{
		{"vocabulary", "/v1/vocabularies", map[string]any{"name": "Ops", "key": "ops", "events": []map[string]any{{"event_type": "paged", "message_template": "x"}}},
			map[string]any{"description": "hand edit"}},
		{"template", "/v1/templates", map[string]any{"name": "Infra", "key": "infra"}, map[string]any{"description": "hand edit"}},
		{"project", "/v1/projects", map[string]any{"name": "Infra", "key": "infra-prj", "channel_name": "#infra", "channel_already_exists": true},
			map[string]any{"description": "hand edit"}},
		{"instance", "/v1/instances", map[string]any{"name": "Queue", "key": "queue", "template_id": "infra", "team_id": "t1"},
			map[string]any{"name": "Queue 2"}},
	}
	paths := map[string]string{}
	for _, o := range objs {
		// Deploying needs policy:operate: writer may not set the provenance.
		f.want(f.do("writer", http.MethodPost, o.create, o.body, true), http.StatusForbidden, "writer config-apply create "+o.kind)
		rr := f.do("ops", http.MethodPost, o.create, o.body, true)
		f.want(rr, http.StatusCreated, "ops config-apply create "+o.kind)
		var created struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &created)
		paths[o.kind] = o.create + "/" + created.Key
	}
	for _, o := range objs {
		p := paths[o.kind]
		rr := f.do("writer", http.MethodPatch, p, o.patch, false)
		f.want(rr, http.StatusForbidden, "writer hand edit of deployed "+o.kind)
		if !strings.Contains(rr.Body.String(), "deployed from config files") || !strings.Contains(rr.Body.String(), "policy:operate") {
			t.Errorf("403 message for %s: %s", o.kind, rr.Body)
		}
		f.want(f.do("writer", http.MethodPatch, p, o.patch, true), http.StatusForbidden, "writer spoofing config apply on "+o.kind)
		f.want(f.do("ops", http.MethodPatch, p, o.patch, false), http.StatusOK, "ops hand edit of deployed "+o.kind)
	}
	// Deletes (instance first: it uses the template).
	for _, kind := range []string{"instance", "project", "template", "vocabulary"} {
		f.want(f.do("writer", http.MethodDelete, paths[kind], nil, false), http.StatusForbidden, "writer delete of deployed "+kind)
		f.want(f.do("ops", http.MethodDelete, paths[kind], nil, false), http.StatusNoContent, "ops delete of deployed "+kind)
	}

	// Objects created by hand stay editable by writers until apply marks them.
	f.want(f.do("writer", http.MethodPost, "/v1/templates", map[string]any{"name": "Hand", "key": "hand"}, false), http.StatusCreated, "writer create")
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/hand", map[string]any{"description": "x"}, false), http.StatusOK, "writer edit of hand-made template")
	mark := map[string]any{"kind": "template", "id": "hand"}
	f.want(f.do("writer", http.MethodPost, "/v1/config/deployed", mark, false), http.StatusForbidden, "writer mark")
	f.want(f.do("ops", http.MethodPost, "/v1/config/deployed", mark, false), http.StatusOK, "ops mark")
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/hand", map[string]any{"description": "y"}, false), http.StatusForbidden, "writer edit after mark")
	f.want(f.do("ops", http.MethodPost, "/v1/config/deployed", map[string]any{"kind": "template", "id": "nope"}, false), http.StatusNotFound, "mark unknown")
}

func TestConfigDeploy_PolicyDisabledAllowsHandEdits(t *testing.T) {
	f := newConfigDeployFixture(t, false)
	f.want(f.do("writer", http.MethodPost, "/v1/templates", map[string]any{"name": "Infra", "key": "infra"}, true), http.StatusCreated, "create")
	ok, err := f.store.IsConfigDeployed(context.Background(), domain.ConfigKindTemplate, func() string {
		tpl, err := f.store.GetTemplateByKey(context.Background(), "infra")
		if err != nil {
			t.Fatal(err)
		}
		return tpl.ID
	}())
	if err != nil || !ok {
		t.Fatalf("not marked: %v %v", ok, err)
	}
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/infra", map[string]any{"description": "x"}, false), http.StatusOK, "hand edit without a policy")
}

func TestVocabularyAndInstanceWrites(t *testing.T) {
	f := newConfigDeployFixture(t, true)
	f.want(f.do("writer", http.MethodPost, "/v1/vocabularies", map[string]any{"name": "Ops", "key": "ops", "release_event": "shipped",
		"events": []map[string]any{{"event_type": "a", "message_template": "A"}, {"event_type": "a", "message_template": "B"}}}, false),
		http.StatusBadRequest, "duplicate event types")
	f.want(f.do("writer", http.MethodPost, "/v1/vocabularies", map[string]any{"name": "Ops", "key": "ops", "description": "d",
		"events": []map[string]any{{"event_type": "a", "message_template": "A", "metadata_keys": []string{"k"}}}}, false), http.StatusCreated, "create")
	rr := f.do("writer", http.MethodPatch, "/v1/vocabularies/ops", map[string]any{"description": "", "events": []map[string]any{}}, false)
	f.want(rr, http.StatusOK, "patch")
	var v vocabularyResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &v)
	if v.Name != "Ops" || v.Description != "" || len(v.Events) != 0 {
		t.Errorf("patched vocabulary = %+v", v)
	}
	// A vocabulary in use can't be deleted.
	f.want(f.do("writer", http.MethodPost, "/v1/projects", map[string]any{"name": "P", "key": "p", "channel_name": "#p",
		"vocabulary_id": "ops", "description": "d", "channel_already_exists": true}, false), http.StatusCreated, "project")
	f.want(f.do("writer", http.MethodDelete, "/v1/vocabularies/ops", nil, false), http.StatusConflict, "delete used vocabulary")
	// clear_description on projects and templates.
	rr = f.do("writer", http.MethodPatch, "/v1/projects/p", map[string]any{"clear_description": true}, false)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), `"description"`) {
		t.Errorf("clear project description = %d %s", rr.Code, rr.Body)
	}

	// Instances with work items can't be deleted.
	f.want(f.do("writer", http.MethodPost, "/v1/templates", map[string]any{"name": "T", "key": "t"}, false), http.StatusCreated, "template")
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/t", map[string]any{
		"steps": []map[string]any{{"id": "stp_t1", "key": "a", "name": "A", "type": "task", "position": 0},
			{"id": "stp_t2", "key": "b", "name": "B", "type": "task", "position": 1}},
	}, false), http.StatusOK, "template steps")
	f.want(f.do("writer", http.MethodPost, "/v1/instances", map[string]any{"name": "I", "key": "i", "template_id": "t", "team_id": "t1"}, false),
		http.StatusCreated, "instance")
	f.want(f.do("writer", http.MethodPost, "/v1/instances/i/items", map[string]any{"title": "x"}, false), http.StatusCreated, "item")
	f.want(f.do("writer", http.MethodDelete, "/v1/instances/i", nil, false), http.StatusConflict, "delete instance with items")
	// The step holding the item can't be dropped; the other one can, and
	// renaming keeps the item where it is.
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/t", map[string]any{
		"steps": []map[string]any{{"id": "stp_t2", "key": "b", "name": "B", "type": "task", "position": 1}},
	}, false), http.StatusConflict, "drop step holding an item")
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/t", map[string]any{
		"steps": []map[string]any{{"id": "stp_t1", "key": "first", "name": "First", "type": "task", "position": 0}},
	}, false), http.StatusOK, "drop free step and rename")
	f.want(f.do("writer", http.MethodDelete, "/v1/instances/nope", nil, false), http.StatusNotFound, "delete unknown instance")
}
