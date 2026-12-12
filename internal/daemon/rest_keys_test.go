// SPDX-License-Identifier: GPL-2.0-only
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

func TestKeyRoutes_CRUD(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1.0.0"))
	registerKeyRoutes(api, store, nil)

	body, _ := json.Marshal(map[string]any{
		"name":      "ci-agent",
		"principal": "agent-ci",
		"project":   "flow",
		"groups":    []string{"agent-build"},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/keys", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /v1/keys = %d body=%s", rr.Code, rr.Body.String())
	}

	var out struct {
		Key       apiKeyResponse `json:"key"`
		Plaintext string         `json:"plaintext_api_key"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.Plaintext, flowauth.KeyPrefix) {
		t.Fatalf("unexpected plaintext key: %q", out.Plaintext)
	}

	// GET /v1/keys never exposes plaintext or hash.
	listReq := httptest.NewRequest(http.MethodGet, "/v1/keys", nil)
	listRR := httptest.NewRecorder()
	mux.ServeHTTP(listRR, listReq)
	if listRR.Code != http.StatusOK {
		t.Fatalf("GET /v1/keys = %d", listRR.Code)
	}
	if strings.Contains(listRR.Body.String(), out.Plaintext) {
		t.Fatalf("GET /v1/keys leaked plaintext")
	}

	// Revoke via DELETE.
	delReq := httptest.NewRequest(http.MethodDelete, "/v1/keys/"+out.Key.ID, nil)
	delRR := httptest.NewRecorder()
	mux.ServeHTTP(delRR, delReq)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE /v1/keys = %d", delRR.Code)
	}

	stored, err := store.GetAPIKeyByHash(context.Background(), flowauth.HashKey(out.Plaintext))
	if err != nil || stored.RevokedAt == nil {
		t.Fatalf("expected revoked key in store, got %+v err=%v", stored, err)
	}
}
