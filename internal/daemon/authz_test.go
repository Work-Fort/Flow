// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

func TestDaemon_PolicyAndScopedKeyAuthz(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	_ = store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"})
	_ = store.CreateProject(ctx, &domain.Project{ID: "prj_flow", Name: "flow", ChannelName: "#flow", VocabularyID: "voc_sdlc"})
	_ = store.CreateProject(ctx, &domain.Project{ID: "prj_hive", Name: "hive", ChannelName: "#hive", VocabularyID: "voc_sdlc"})

	adminPlain, adminID, adminHash, err := flowauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.CreateAPIKey(ctx, &domain.APIKey{
		ID: adminID, Name: "admin-key", Principal: "alice", Groups: []string{"admin"}, KeyHash: adminHash,
	})

	opsPlain, opsID, opsHash, err := flowauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	_ = store.CreateAPIKey(ctx, &domain.APIKey{
		ID: opsID, Name: "ops-key", Principal: "agent-ops", Project: "flow", Groups: []string{"ops"}, KeyHash: opsHash,
	})

	polPath := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{
		"flow": [
			{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
			{"project": "self", "principals": ["group:ops"], "capabilities": ["project:read", "audit:read"]},
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rel, err := policy.NewReloader(ctx, polPath, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer rel.Close()

	srv, _ := NewServer(ServerConfig{
		Evaluators: evaluators.New(),
		Store:      store,
		Policy:     rel,
		Health:     NewHealthService(),
	})

	doReq := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		return rr
	}

	// Unauthenticated request to protected endpoint returns 401; health returns 200.
	if rr := doReq(http.MethodGet, "/v1/projects/prj_flow", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth /v1/projects/prj_flow = %d, want 401", rr.Code)
	}
	if rr := doReq(http.MethodGet, "/v1/health", "", nil); rr.Code != http.StatusOK {
		t.Fatalf("/v1/health = %d, want 200", rr.Code)
	}

	// Ops key can read own project ("flow") and audit, but cannot read "hive" or create a project.
	if rr := doReq(http.MethodGet, "/v1/projects/prj_flow", opsPlain, nil); rr.Code != http.StatusOK {
		t.Fatalf("ops read own project = %d body=%s", rr.Code, rr.Body.String())
	}
	if rr := doReq(http.MethodGet, "/v1/projects/prj_hive", opsPlain, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("ops read other project = %d, want 403", rr.Code)
	}
	if rr := doReq(http.MethodPost, "/v1/projects", opsPlain, map[string]any{"name": "x", "channel_name": "#x"}); rr.Code != http.StatusForbidden {
		t.Fatalf("ops create project = %d, want 403", rr.Code)
	}

	// Admin key can read both projects and mint/list/revoke keys.
	if rr := doReq(http.MethodGet, "/v1/projects/prj_hive", adminPlain, nil); rr.Code != http.StatusOK {
		t.Fatalf("admin read hive = %d body=%s", rr.Code, rr.Body.String())
	}
	rrCreate := doReq(http.MethodPost, "/v1/keys", adminPlain, map[string]any{
		"name": "temp-key", "principal": "bot-temp", "project": "flow",
	})
	if rrCreate.Code != http.StatusCreated {
		t.Fatalf("create key = %d body=%s", rrCreate.Code, rrCreate.Body.String())
	}
	var created struct {
		Key struct {
			ID string `json:"id"`
		} `json:"key"`
		Plaintext string `json:"plaintext_api_key"`
	}
	if err := json.NewDecoder(rrCreate.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if rr := doReq(http.MethodDelete, "/v1/keys/"+created.Key.ID, adminPlain, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("revoke key = %d body=%s", rr.Code, rr.Body.String())
	}
	if rr := doReq(http.MethodGet, "/v1/projects/prj_flow", created.Plaintext, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("revoked key status = %d, want 401", rr.Code)
	}
}

// A project created before ID-like names were refused may be named like the ID
// of another one. It must not gain that project's rules.
func TestPolicyProjectNamedLikeAnID(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}); err != nil {
		t.Fatal(err)
	}
	for id, name := range map[string]string{"prj_aaaaaaaa": "flow", "prj_bbbbbbbb": "prj_aaaaaaaa"} {
		if err := store.CreateProject(ctx, &domain.Project{ID: id, Name: name, ChannelName: "#" + id, VocabularyID: "voc_sdlc"}); err != nil {
			t.Fatal(err)
		}
	}
	caps := []string{"project:read", "project:write", "audit:read", "bot:manage"}
	offline := policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}
	mgr, err := policy.NewManager(ctx, store, nil, []string{"root"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Replace(ctx, offline, &policy.Policy{Flow: []policy.Rule{
		{Project: "prj_aaaaaaaa", Principals: []string{"rule-a"}, Capabilities: caps},
		{Project: "prj_bbbbbbbb", Principals: []string{"rule-b"}, Capabilities: caps},
		{Project: "self", Principals: []string{"own"}, Capabilities: caps},
	}}); err != nil {
		t.Fatal(err)
	}
	srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Policy: mgr, Health: NewHealthService()})

	tokens := map[string]string{}
	// "own" holds a key scoped to the second project by its ID-like name.
	for user, project := range map[string]string{"root": "", "rule-a": "", "rule-b": "", "own": "prj_aaaaaaaa"} {
		plain, id, hash, err := flowauth.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAPIKey(ctx, &domain.APIKey{ID: id, Name: user, Principal: user, Project: project, KeyHash: hash}); err != nil {
			t.Fatal(err)
		}
		tokens[user] = plain
	}
	do := func(user, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokens[user])
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		return rr
	}

	for _, c := range []struct {
		user, target, caller string
		want                 bool
	}{
		{"rule-a", "prj_aaaaaaaa", "", true},
		{"rule-a", "prj_bbbbbbbb", "", false},
		{"rule-b", "prj_aaaaaaaa", "", false},
		{"rule-b", "prj_bbbbbbbb", "", true},
		{"own", "prj_aaaaaaaa", "prj_bbbbbbbb", false},
		{"own", "prj_bbbbbbbb", "prj_bbbbbbbb", true},
	} {
		want := http.StatusForbidden
		if c.want {
			want = http.StatusOK
		}
		if rr := do(c.user, http.MethodGet, "/v1/projects/"+c.target, nil); rr.Code != want {
			t.Errorf("%s GET %s = %d, want %d", c.user, c.target, rr.Code, want)
		}
		rr := do("root", http.MethodPost, "/v1/policy/check", map[string]any{
			"username": c.user, "capability": "project:read", "target_project": c.target, "caller_project": c.caller,
		})
		var out struct {
			Allowed bool `json:"allowed"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil || rr.Code != http.StatusOK || out.Allowed != c.want {
			t.Errorf("eval %+v = %d %s", c, rr.Code, rr.Body)
		}
	}

	// Requests that take an ID or a name check the project that they then use:
	// the value is an ID first, and audit events are stored under the name.
	for project, name := range map[string]string{"prj_aaaaaaaa": "flow", "prj_bbbbbbbb": "prj_aaaaaaaa"} {
		if err := store.RecordAuditEvent(ctx, &domain.AuditEvent{Type: domain.AuditEventAgentClaimed, AgentID: "ag_" + project, Project: name}); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct{ user, project, name string }{
		{"rule-a", "prj_aaaaaaaa", "flow"},
		{"rule-a", "flow", "flow"},
		{"rule-a", "prj_bbbbbbbb", ""},
		{"rule-b", "prj_bbbbbbbb", "prj_aaaaaaaa"},
		{"rule-b", "prj_aaaaaaaa", ""},
	} {
		audit := do(c.user, http.MethodGet, "/v1/audit?project_id="+c.project, nil)
		mint := do(c.user, http.MethodPost, "/v1/keys", map[string]any{"name": "k", "principal": fmt.Sprintf("agent-%d", i), "project": " " + c.project})
		if c.name == "" {
			if audit.Code != http.StatusForbidden || mint.Code != http.StatusForbidden {
				t.Errorf("%+v: audit = %d, mint = %d, want 403", c, audit.Code, mint.Code)
			}
			continue
		}
		var events struct {
			Events []struct {
				Project string `json:"project"`
			} `json:"events"`
		}
		var key struct {
			Key struct {
				Project string `json:"project"`
			} `json:"key"`
		}
		if err := json.Unmarshal(audit.Body.Bytes(), &events); err != nil || len(events.Events) != 1 || events.Events[0].Project != c.name {
			t.Errorf("%+v: audit = %d %s", c, audit.Code, audit.Body)
		}
		if err := json.Unmarshal(mint.Body.Bytes(), &key); err != nil || key.Key.Project != c.name {
			t.Errorf("%+v: mint = %d %s", c, mint.Code, mint.Body)
		}
	}

	// Such a project can still be edited while it keeps its name.
	if rr := do("rule-b", http.MethodPatch, "/v1/projects/prj_bbbbbbbb", map[string]any{"name": "prj_aaaaaaaa", "description": "x"}); rr.Code != http.StatusOK {
		t.Errorf("edit without a rename = %d %s", rr.Code, rr.Body)
	}
	// A deleted or unknown project stays denied, except by "*".
	if rr := do("rule-a", http.MethodGet, "/v1/projects/prj_cccccccc", nil); rr.Code != http.StatusForbidden {
		t.Errorf("unknown project = %d, want 403", rr.Code)
	}
}

func TestFindProjectByIDKeyOrName(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}); err != nil {
		t.Fatal(err)
	}
	// prj_b is named like prj_a's key: the key wins over the name.
	for _, p := range []*domain.Project{
		{ID: "prj_a", Name: "Alpha", Key: "alpha-key", ChannelName: "a", VocabularyID: "voc_sdlc"},
		{ID: "prj_b", Name: "alpha-key", Key: "beta", ChannelName: "b", VocabularyID: "voc_sdlc"},
	} {
		if err := store.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	a := NewAuthzService(store, nil)
	for ref, want := range map[string]string{"prj_a": "prj_a", "alpha-key": "prj_a", "beta": "prj_b", "Alpha": "prj_a"} {
		got, err := a.FindProject(ctx, ref)
		if err != nil || got.ID != want {
			t.Errorf("FindProject(%q) = %+v, %v; want %s", ref, got, err, want)
		}
	}
	if _, err := a.FindProject(ctx, "nope"); err == nil {
		t.Error("FindProject(nope) found a project")
	}
}
