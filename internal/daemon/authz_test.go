// SPDX-License-Identifier: GPL-2.0-only
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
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
		Store:  store,
		Policy: rel,
		Health: NewHealthService(),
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
