// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func TestHealth_LivenessReturns200(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	c := harness.NewClientNoAuth(env.Daemon.BaseURL())
	status, body, err := c.GetJSON("/v1/health", nil)
	if err != nil {
		t.Fatalf("get /v1/health: %v", err)
	}
	// Flow's HandleHealth returns 200 (healthy), 218 (degraded), or 503
	// (unhealthy). On a fresh daemon with the SQLite check passing, expect 200.
	if status != http.StatusOK {
		t.Fatalf("/v1/health status=%d body=%s", status, body)
	}
	// Cross-check that the bundled fakes are actually carrying traffic:
	// during daemon init the Sharkfin adapter calls Register, which the
	// fake records. A regression in Pylon discovery, the adapter switch,
	// or the fake's wire format would leave Registered() false even
	// though /v1/health succeeds (Sharkfin failures are logged, not
	// fatal). Assert here so a silent break surfaces immediately.
	if !env.Sharkfin.Registered() {
		t.Fatal("fake Sharkfin never received Register during daemon init — adapter or wiring broken")
	}
}

func TestHealth_UIHealthReturnsManifest(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	resp, err := http.Get(env.Daemon.BaseURL() + "/ui/health")
	if err != nil {
		t.Fatalf("get /ui/health: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("/ui/health status=%d", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("/ui/health Cache-Control = %q, want no-cache", cc)
	}

	var manifest struct {
		Status  string `json:"status"`
		Name    string `json:"name"`
		Label   string `json:"label"`
		Route   string `json:"route"`
		Display string `json:"display"`
		Version string `json:"version"`
		UIHash  string `json:"ui_hash"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&manifest); err != nil {
		t.Fatalf("decode /ui/health: %v", err)
	}
	if manifest.Name != "flow" || manifest.Label != "Workflows" || manifest.Display != "nav" || manifest.Version == "" {
		t.Errorf("unexpected /ui/health manifest: %+v", manifest)
	}
	if resp.StatusCode == http.StatusOK && len(manifest.UIHash) != 16 {
		t.Errorf("ui_hash len = %d (%q), want 16 when embedded UI is served", len(manifest.UIHash), manifest.UIHash)
	}
}

// TestCommands_Discovery follows /ui/health to the slash commands and their
// completions, which need a sign-in.
func TestCommands_Discovery(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	anon := harness.NewClientNoAuth(env.Daemon.BaseURL())
	var manifest struct {
		CommandsPath   string   `json:"commands_path"`
		EntityPrefixes []string `json:"entity_prefixes"`
		Icon           string   `json:"icon"`
	}
	// 503 without the embedded UI, with the same body.
	_, body, err := anon.GetJSON("/ui/health", nil)
	if err == nil {
		err = json.Unmarshal(body, &manifest)
	}
	if err != nil {
		t.Fatal(err)
	}
	if manifest.CommandsPath != "/v1/commands" || len(manifest.EntityPrefixes) != 4 || manifest.Icon == "" {
		t.Fatalf("manifest = %+v", manifest)
	}
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-001", "tester", "Tester", "user"))
	var commands struct {
		Commands []struct {
			Name                string `json:"name"`
			CompletionsEndpoint string `json:"completions_endpoint"`
		} `json:"commands"`
	}
	if status, body, err := c.GetJSON(manifest.CommandsPath, &commands); err != nil || status != http.StatusOK || len(commands.Commands) != 2 {
		t.Fatalf("commands: status=%d body=%s err=%v", status, body, err)
	}
	for _, cmd := range commands.Commands {
		path := cmd.CompletionsEndpoint + "?q=x&limit=5"
		if status, body, err := c.GetJSON(path, nil); err != nil || status != http.StatusOK {
			t.Errorf("%s: status=%d body=%s err=%v", path, status, body, err)
		}
		if status, _, err := anon.GetJSON(path, nil); err != nil || status != http.StatusUnauthorized {
			t.Errorf("anonymous %s: status=%d err=%v, want 401", path, status, err)
		}
	}
}
