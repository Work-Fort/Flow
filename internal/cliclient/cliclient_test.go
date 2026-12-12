// SPDX-License-Identifier: Apache-2.0
package cliclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestRegisterFlags_NoRawTokenFlag(t *testing.T) {
	var opts Options
	cmd := &cobra.Command{Use: "test"}
	RegisterFlags(cmd, &opts)
	if f := cmd.Flags().Lookup("token"); f != nil {
		t.Fatalf("expected --token flag to be absent from argv, got %+v", f)
	}
	for _, want := range []string{"url", "host", "port", "identity", "token-file", "credentials-file", "client-cert", "client-key", "ca-cert"} {
		if cmd.Flags().Lookup(want) == nil {
			t.Errorf("missing expected flag --%s", want)
		}
	}
}

func TestResolveFromDir_WorkspaceWalkUpAndIdentity(t *testing.T) {
	ws := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("FLOW_TOKEN", "")
	t.Setenv("FLOW_TOKEN_FILE", "")
	t.Setenv("FLOW_CREDENTIALS_FILE", "")
	t.Setenv("FLOW_URL", "")
	t.Setenv("FLOW_IDENTITY", "")

	flowDir := filepath.Join(ws, ".flow")
	idDir := filepath.Join(flowDir, "identities")
	if err := os.MkdirAll(idDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(flowDir, "config.yaml"), []byte("url: https://flow.example.test:17443\nidentity: builder\nca_cert: ca.pem\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idDir, "builder"), []byte("flk_test_identity_secret\n"), 0600); err != nil {
		t.Fatal(err)
	}

	nested := filepath.Join(ws, "a", "b", "c")
	if err := os.MkdirAll(nested, 0755); err != nil {
		t.Fatal(err)
	}

	var opts Options
	cmd := &cobra.Command{Use: "test"}
	RegisterFlags(cmd, &opts)
	opts.ResolveFromDir(cmd, nested)

	if opts.EffectiveURL() != "https://flow.example.test:17443" {
		t.Fatalf("EffectiveURL = %q, want https://flow.example.test:17443", opts.EffectiveURL())
	}
	if opts.CACert != filepath.Join(flowDir, "ca.pem") {
		t.Fatalf("CACert = %q, want %q", opts.CACert, filepath.Join(flowDir, "ca.pem"))
	}
	tok, err := opts.ReadToken()
	if err != nil {
		t.Fatalf("ReadToken: %v", err)
	}
	if tok != "flk_test_identity_secret" {
		t.Fatalf("tok = %q, want flk_test_identity_secret", tok)
	}
}

func TestReadToken_JSONAndRawPrecedenceAndDynamicReload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("FLOW_TOKEN", "env-token")

	credPath := filepath.Join(dir, "creds.json")
	if err := os.WriteFile(credPath, []byte(`{"token":"json-tok-1"}`), 0600); err != nil {
		t.Fatal(err)
	}

	var opts Options
	cmd := &cobra.Command{Use: "test"}
	RegisterFlags(cmd, &opts)
	if err := cmd.Flags().Set("credentials-file", credPath); err != nil {
		t.Fatal(err)
	}
	opts.ResolveFromDir(cmd, dir)

	tok, err := opts.ReadToken()
	if err != nil {
		t.Fatal(err)
	}
	if tok != "json-tok-1" {
		t.Fatalf("tok = %q, want json-tok-1", tok)
	}

	// Rotate credentials on disk without recreating Options.
	if err := os.WriteFile(credPath, []byte(`{"api_key":"json-tok-2"}`), 0600); err != nil {
		t.Fatal(err)
	}
	tok2, err := opts.ReadToken()
	if err != nil {
		t.Fatal(err)
	}
	if tok2 != "json-tok-2" {
		t.Fatalf("rotated tok = %q, want json-tok-2", tok2)
	}
}

func TestAPIClient_DoJSON_SuccessAndAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer flk_api_test" {
			http.Error(w, `{"detail":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/ok" {
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"title":"Forbidden","status":403,"detail":"self-approval is not permitted"}`))
	}))
	defer srv.Close()

	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_api_test"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := Options{BaseURL: srv.URL, TokenFile: tokFile}
	client, err := opts.NewAPIClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}

	var out map[string]string
	if _, err := client.DoJSON(context.Background(), http.MethodGet, "/v1/ok", nil, &out); err != nil {
		t.Fatalf("DoJSON /v1/ok: %v", err)
	}
	if out["status"] != "ok" {
		t.Fatalf("out = %+v", out)
	}

	_, err = client.DoJSON(context.Background(), http.MethodPost, "/v1/fail", map[string]string{"x": "y"}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("expected *APIError, got %T (%v)", err, err)
	}
	if apiErr.StatusCode != http.StatusForbidden || apiErr.Message != "self-approval is not permitted" {
		t.Fatalf("apiErr = %+v", apiErr)
	}
}
