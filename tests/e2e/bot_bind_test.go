// SPDX-License-Identifier: GPL-2.0-only
package e2e_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func bytesContains(b []byte, s string) bool {
	return bytes.Contains(b, []byte(s))
}

func TestBot_BindUnbind(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	tok := env.Daemon.SignJWT("svc", "flow", "Flow", "service")
	c := harness.NewClient(env.Daemon.BaseURL(), tok)

	var prj struct {
		ID string `json:"id"`
	}
	_, _, _ = c.PostJSON("/v1/projects",
		map[string]any{"name": "bot-prj", "channel_name": "#bot-prj"}, &prj)

	// Self-generated flk_ scoped key path.
	var createResp struct {
		Bot struct {
			ID                  string   `json:"id"`
			APIKeyID            string   `json:"api_key_id"`
			HiveRoleAssignments []string `json:"hive_role_assignments"`
		} `json:"bot"`
		PlaintextAPIKey string `json:"plaintext_api_key"`
	}
	status, body, err := c.PostJSON("/v1/projects/"+prj.ID+"/bot", map[string]any{
		"hive_role_assignments": []string{"developer", "reviewer"},
	}, &createResp)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("bind bot: status=%d body=%s err=%v", status, body, err)
	}
	bot := createResp.Bot
	if !strings.HasPrefix(createResp.PlaintextAPIKey, "flk_") {
		t.Fatalf("expected flk_ plaintext key, got %q", createResp.PlaintextAPIKey)
	}
	if bot.APIKeyID == "" || len(bot.HiveRoleAssignments) != 2 {
		t.Errorf("bot row missing fields: %+v", bot)
	}

	// The generated flk_ key can authenticate against the daemon as Bearer <flk_>.
	botClient := harness.NewClient(env.Daemon.BaseURL(), createResp.PlaintextAPIKey)
	if st, b, gErr := botClient.GetJSON("/v1/projects/"+prj.ID, nil); gErr != nil || st != http.StatusOK {
		t.Errorf("bot key auth GET /v1/projects/{id}: status=%d body=%s err=%v", st, b, gErr)
	}

	// GET /v1/projects/{id}/bot never returns plaintext.
	if st, getBody, gErr := c.GetJSON("/v1/projects/"+prj.ID+"/bot", nil); gErr != nil || st != http.StatusOK {
		t.Fatalf("get bot: status=%d err=%v", st, gErr)
	} else if bytesContains(getBody, createResp.PlaintextAPIKey) {
		t.Errorf("GET bot leaked plaintext key")
	}

	// Key file written to the bot-keys dir.
	keyPath := filepath.Join(env.Daemon.BotKeysDir(), bot.ID)
	if _, err := os.Stat(keyPath); os.IsNotExist(err) {
		t.Errorf("key file not created at %s", keyPath)
	}

	// Idempotency: second create returns 409.
	if status, _, _ := c.PostJSON("/v1/projects/"+prj.ID+"/bot", map[string]any{
		"bring_your_own_key": true, "api_key": "flk_other", "api_key_id": "flk_2",
	}, nil); status != http.StatusConflict {
		t.Errorf("expected 409 on duplicate bind, got %d", status)
	}

	// Unbind clears the row.
	if status, _, _ := c.DeleteJSON("/v1/projects/" + prj.ID + "/bot"); status != http.StatusNoContent {
		t.Errorf("delete bot: %d", status)
	}
	if status, _, _ := c.GetJSON("/v1/projects/"+prj.ID+"/bot", nil); status != http.StatusNotFound {
		t.Errorf("get bot after delete: status=%d, want 404", status)
	}

	// Key file removed after unbind.
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Errorf("key file not removed after unbind: %s", keyPath)
	}

	// Project delete now succeeds.
	if status, _, _ := c.DeleteJSON("/v1/projects/" + prj.ID); status != http.StatusNoContent {
		t.Errorf("delete project after unbind: %d", status)
	}
}
