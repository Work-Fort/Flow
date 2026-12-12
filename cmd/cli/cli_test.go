// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func newTestRoot(t *testing.T, serverURL, tokenFile string) *cobra.Command {
	t.Helper()
	t.Setenv("FLOW_URL", serverURL)
	t.Setenv("FLOW_TOKEN_FILE", tokenFile)
	root := &cobra.Command{Use: "flow", SilenceUsage: true, SilenceErrors: true}
	for _, c := range Commands() {
		root.AddCommand(c)
	}
	return root
}

func TestCLI_NoRawTokenFlagAcrossCommands(t *testing.T) {
	for _, c := range Commands() {
		if f := c.PersistentFlags().Lookup("token"); f != nil {
			t.Fatalf("command %q exposes raw --token flag", c.Use)
		}
		if f := c.Flags().Lookup("token"); f != nil {
			t.Fatalf("command %q exposes local --token flag", c.Use)
		}
	}
}

func TestCLI_AccessRequestAndItemsSync(t *testing.T) {
	var seenCreateFields map[string]any
	var seenTransitionID string
	var seenSync bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer flk_cli_tok" {
			http.Error(w, `{"detail":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/instances":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "ins_ar", "template_id": "tpl_builtin_access_request", "status": "active", "name": "access-requests"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/instances/ins_ar/items":
			var body struct {
				Fields map[string]any `json:"fields"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenCreateFields = body.Fields
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "wi_ar_9", "instance_id": "ins_ar", "current_step_id": "stp_ar_requested", "title": "Access request",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/items/wi_ar_9/transition":
			var body struct {
				TransitionID string `json:"transition_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenTransitionID = body.TransitionID
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "wi_ar_9", "instance_id": "ins_ar", "current_step_id": "stp_ar_approval", "title": "Access request",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/items/wi_sync_1/sync":
			seenSync = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"work_item":    map[string]any{"id": "wi_sync_1", "current_step_id": "stp_df_done"},
				"transitioned": true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/templates":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "tpl_builtin_access_request", "name": "access-request", "version": 1, "description": "Zero-trust access"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0600); err != nil {
		t.Fatal(err)
	}

	root := newTestRoot(t, srv.URL, tokFile)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetIn(strings.NewReader("Need read/write for release automation"))
	root.SetArgs([]string{
		"access", "request",
		"--target-repo", "org/app",
		"--scope", "write",
		"--justification-file", "-",
		"--json",
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("access request failed: %v", err)
	}
	if seenTransitionID != "trn_ar_submit" {
		t.Fatalf("transition_id = %q, want trn_ar_submit", seenTransitionID)
	}
	if seenCreateFields["target_repo"] != "org/app" || seenCreateFields["justification"] != "Need read/write for release automation" {
		t.Fatalf("fields = %+v", seenCreateFields)
	}

	out.Reset()
	root2 := newTestRoot(t, srv.URL, tokFile)
	root2.SetOut(&out)
	root2.SetArgs([]string{"items", "sync", "wi_sync_1"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("items sync failed: %v", err)
	}
	if !seenSync || !strings.Contains(out.String(), "transitioned=true") {
		t.Fatalf("sync output = %q", out.String())
	}

	out.Reset()
	root3 := newTestRoot(t, srv.URL, tokFile)
	root3.SetOut(&out)
	root3.SetArgs([]string{"templates", "list"})
	if err := root3.Execute(); err != nil {
		t.Fatalf("templates list failed: %v", err)
	}
	if !strings.Contains(out.String(), "access-request") {
		t.Fatalf("templates list output = %q", out.String())
	}
}
