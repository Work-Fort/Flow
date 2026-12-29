// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type relayRequest struct {
	header http.Header
	body   string
}

// TestPush_WakeSurvivesCrash registers a device, kills the daemon while the
// relay is down, and checks that the wake still comes afterwards, with the same
// key and a new proof, and that the device then reads everything. Nobody is
// connected to the notification stream.
func TestPush_WakeSurvivesCrash(t *testing.T) {
	var status atomic.Int64
	status.Store(http.StatusServiceUnavailable)
	wakes := make(chan relayRequest, 100)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/wake" {
			t.Errorf("relay got %s %s", r.Method, r.URL)
		}
		w.WriteHeader(int(status.Load()))
		wakes <- relayRequest{r.Header, string(b)}
	}))
	defer relay.Close()
	next := func() relayRequest {
		t.Helper()
		select {
		case r := <-wakes:
			return r
		case <-time.After(20 * time.Second):
			t.Fatal("no wake")
			return relayRequest{}
		}
	}

	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--push-relay-url", relay.URL))
	defer env.Cleanup(t)
	kaz := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user"))
	agent := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-req", "requester-agent", "Requester", "service"))

	type senderInfo struct {
		KeyID  string            `json:"sender_key_id"`
		Origin string            `json:"relay_origin"`
		JWK    map[string]string `json:"sender_public_key_jwk"`
	}
	var before, after senderInfo
	if code, body, err := kaz.GetJSON("/v1/push/sender-info", &before); err != nil || code != http.StatusOK || before.KeyID == "" ||
		before.Origin != relay.URL || before.JWK["x"] == "" || before.JWK["d"] != "" {
		t.Fatalf("sender info: %d %s %v", code, body, err)
	}
	const token = "s3cret-wake-token"
	if code, body, err := kaz.PostJSON("/v1/me/push-registrations", map[string]any{"relay": map[string]any{
		"registration_id": "reg-1", "generation": 1, "wake_token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}}, nil); err != nil || code != http.StatusCreated || strings.Contains(string(body), token) {
		t.Fatalf("register: %d %s %v", code, body, err)
	}

	var inst struct {
		ID string `json:"id"`
	}
	if code, body, err := agent.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_human_action", "team_id": "t", "name": "asks",
	}, &inst); err != nil || code != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", code, body, err)
	}
	var items []string
	for _, title := range []string{"First secret ask", "Second secret ask"} {
		var item struct {
			ID string `json:"id"`
		}
		if code, body, err := agent.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
			"title": title, "assigned_agent_id": "kaz",
		}, &item); err != nil || code != http.StatusCreated {
			t.Fatalf("create item: %d %s %v", code, body, err)
		}
		items = append(items, item.ID)
	}

	first := next()
	env.Daemon.Restart(t)
	for len(wakes) > 0 {
		<-wakes
	}
	status.Store(http.StatusAccepted)
	again := next()
	if k := first.header.Get("Idempotency-Key"); k == "" || again.header.Get("Idempotency-Key") != k {
		t.Fatalf("keys %q, then %q", k, again.header.Get("Idempotency-Key"))
	}
	if first.header.Get("DPoP") == "" || first.header.Get("DPoP") == again.header.Get("DPoP") || again.header.Get("Authorization") != "DPoP "+token {
		t.Fatalf("headers %v, then %v", first.header, again.header)
	}
	for _, r := range []relayRequest{first, again} {
		if strings.Contains(r.body, "secret") || strings.Contains(r.body, "wi_") || strings.Contains(r.body, "kaz") {
			t.Fatalf("a wake has content: %s", r.body)
		}
	}

	type page struct {
		Notifications []struct {
			ID      string `json:"id"`
			Channel string `json:"channel"`
		} `json:"notifications"`
		Dismissals []struct {
			Channel string `json:"channel"`
			UpToID  string `json:"up_to_id"`
		} `json:"dismissals"`
		NextCursor string `json:"next_cursor"`
	}
	var p page
	if code, body, err := kaz.GetJSON("/v1/me/notifications?surface=mobile&since=0", &p); err != nil || code != http.StatusOK ||
		len(p.Notifications) != 2 || p.Notifications[0].Channel != items[0] || p.Notifications[1].Channel != items[1] {
		t.Fatalf("pull: %d %s %v", code, body, err)
	}
	if code, body, err := kaz.PostJSON("/v1/items/"+items[0]+"/transition", map[string]any{"transition_id": "complete", "reason": "done"}, nil); err != nil || code != http.StatusOK {
		t.Fatalf("complete: %d %s %v", code, body, err)
	}
	var q page
	if code, body, err := kaz.GetJSON("/v1/me/notifications?surface=mobile&since="+p.NextCursor, &q); err != nil || code != http.StatusOK ||
		len(q.Notifications) != 0 || len(q.Dismissals) != 1 || q.Dismissals[0].Channel != items[0] || q.Dismissals[0].UpToID != p.Notifications[0].ID {
		t.Fatalf("second pull: %d %s %v", code, body, err)
	}

	if _, _, err := kaz.GetJSON("/v1/push/sender-info", &after); err != nil || after.KeyID != before.KeyID {
		t.Fatalf("the sender key changed: %s, then %s (%v)", before.KeyID, after.KeyID, err)
	}
	var key struct {
		RawKey string `json:"plaintext_api_key"`
	}
	if code, body, err := kaz.PostJSON("/v1/keys", map[string]any{"name": "ci", "principal": "ci-bot", "project": "flow"}, &key); err != nil || code != http.StatusCreated || key.RawKey == "" {
		t.Fatalf("create key: %d %s %v", code, body, err)
	}
	if code, _, err := harness.NewClient(env.Daemon.BaseURL(), key.RawKey).GetJSON("/v1/me/push-registrations", nil); err != nil || code != http.StatusForbidden {
		t.Fatalf("API key: %d %v", code, err)
	}

	if out := env.Daemon.LogText(); strings.Contains(out, token) {
		t.Fatal("the daemon logged a wake token")
	}
}
