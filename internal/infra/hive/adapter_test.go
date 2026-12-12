// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHiveAdapter_OutboundIsBearer asserts that the Hive client v0.6.1+
// sends the service token under the Bearer Authorization scheme.
func TestHiveAdapter_OutboundIsBearer(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		// Return a minimal AgentWithRoles response so hiveclient doesn't error.
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id":      "agent-1",
			"name":    "Test Agent",
			"team_id": "team-1",
			"roles":   []any{},
		})
	}))
	defer srv.Close()

	a := New(srv.URL, "hvk_secret")
	// ResolveAgent calls hiveclient.GetAgent which hits GET /v1/agents/:id.
	_, _ = a.ResolveAgent(context.Background(), "agent-1")

	want := "Bearer hvk_secret"
	if gotAuth != want {
		t.Errorf("Authorization = %q, want %q", gotAuth, want)
	}
}
