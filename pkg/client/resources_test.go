// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestResources_TypedReads(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s", r.Method)
		}
		switch r.URL.Path {
		case "/v1/templates/flow-sdlc":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "tpl_1", "key": "flow-sdlc",
				"steps": []map[string]any{{"id": "stp_1", "key": "todo", "approval": map[string]any{"mode": "any", "rejection_step_id": "stp_1"}}}})
		case "/v1/instances/q":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ins_1", "key": "q",
				"integration_configs": []map[string]any{{"adapter_type": "combine", "config": map[string]any{"repo": "x"}}}})
		case "/v1/policy":
			http.Error(w, `{"detail":"needs policy:read"}`, http.StatusForbidden)
		default:
			_, _ = w.Write([]byte("[]"))
		}
	}))
	defer srv.Close()
	c, err := (&Options{BaseURL: srv.URL}).NewAPIClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	tmpl, err := c.GetTemplate(ctx, "flow-sdlc")
	if err != nil || tmpl.Steps[0].Approval.RejectionStepID != "stp_1" {
		t.Fatalf("GetTemplate = %+v, %v", tmpl, err)
	}
	in, err := c.GetInstance(ctx, "q")
	if err != nil || in.IntegrationConfigs[0].AdapterType != "combine" {
		t.Fatalf("GetInstance = %+v, %v", in, err)
	}
	if ps, err := c.ListProjects(ctx); err != nil || len(ps) != 0 {
		t.Fatalf("ListProjects = %v, %v", ps, err)
	}
	_, err = c.GetPolicy(ctx)
	if !IsForbidden(err) {
		t.Fatalf("GetPolicy err = %v, want 403", err)
	}
	if IsForbidden(errors.New("other")) {
		t.Fatal("IsForbidden on a plain error")
	}
}
