// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// readFrame returns the next frame of the notification stream that is not a
// keepalive ping.
func readFrame(t *testing.T, ws *harness.WSClient) map[string]any {
	t.Helper()
	for {
		raw, err := ws.ReadText(10 * time.Second)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		var f map[string]any
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("frame %s: %v", raw, err)
		}
		if f["type"] != "ping" {
			return f
		}
	}
}

func wantBadge(t *testing.T, f map[string]any, n int) {
	t.Helper()
	if f["type"] != "badge" || f["count"] != float64(n) {
		t.Fatalf("want badge %d, got %v", n, f)
	}
}

// TestNotifications_HumanActionRoundTrip subscribes to the notification
// stream, assigns a human-action item to the subscriber, completes it, and
// reconnects with since to replay the dismiss missed while offline.
func TestNotifications_HumanActionRoundTrip(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	tok := env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user")
	kaz := harness.NewClient(env.Daemon.BaseURL(), tok)
	agent := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-req", "requester-agent", "Requester", "service"))

	// Unauthenticated subscribers are refused before the upgrade.
	if _, status, err := harness.DialWS(env.Daemon.BaseURL(), "/v1/notifications/subscribe", "", nil); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("anonymous subscribe: status %d, %v", status, err)
	}

	const query = "/v1/notifications/subscribe?since=0&ping_interval=60s&pong_timeout=150s&dismiss=true"
	ws, _, err := harness.DialWS(env.Daemon.BaseURL(), query, tok, nil)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer ws.Close()
	wantBadge(t, readFrame(t, ws), 0)

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := agent.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_human_action", "team_id": "t", "name": "asks",
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, body, err)
	}
	var item struct {
		ID string `json:"id"`
	}
	if status, body, err := agent.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "Rotate the API key", "assigned_agent_id": "kaz",
	}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: %d %s %v", status, body, err)
	}

	n := readFrame(t, ws)
	id, _ := n["id"].(string)
	if id == "" || n["channel"] != item.ID || n["title"] != "Rotate the API key" || n["urgency"] != "active" ||
		!strings.HasPrefix(n["route"].(string), "/flow/work-items/"+item.ID) || n["sent_at"] == nil {
		t.Fatalf("notification = %v", n)
	}
	wantBadge(t, readFrame(t, ws), 1)

	if status, body, err := kaz.PostJSON("/v1/items/"+item.ID+"/transition", map[string]any{
		"transition_id": "complete", "reason": "rotated",
	}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("complete: %d %s %v", status, body, err)
	}
	d := readFrame(t, ws)
	if d["type"] != "dismiss" || d["channel"] != item.ID || d["up_to_id"] != id {
		t.Fatalf("dismiss = %v", d)
	}
	wantBadge(t, readFrame(t, ws), 0)
	ws.Close()

	// Reconnecting with the last ID seen replays the dismiss.
	again, _, err := harness.DialWS(env.Daemon.BaseURL(), "/v1/notifications/subscribe?since="+id+"&dismiss=true", tok, nil)
	if err != nil {
		t.Fatalf("resubscribe: %v", err)
	}
	defer again.Close()
	if d := readFrame(t, again); d["type"] != "dismiss" || d["channel"] != item.ID || d["up_to_id"] != id {
		t.Fatalf("replayed dismiss = %v", d)
	}
	wantBadge(t, readFrame(t, again), 0)

	// A fresh subscriber sees no dismissed history.
	fresh, _, err := harness.DialWS(env.Daemon.BaseURL(), query, tok, nil)
	if err != nil {
		t.Fatalf("fresh subscribe: %v", err)
	}
	defer fresh.Close()
	wantBadge(t, readFrame(t, fresh), 0)

	// notification_path is not advertised by default.
	_, body, err := kaz.GetJSON("/ui/health", nil)
	var manifest map[string]any
	if err != nil || json.Unmarshal(body, &manifest) != nil || manifest["name"] != "flow" {
		t.Fatalf("/ui/health: %v %s", err, body)
	}
	if _, ok := manifest["notification_path"]; ok {
		t.Fatalf("notification_path advertised by default: %v", manifest)
	}
}

// TestNotifications_AdvertisedPath checks --advertise-notification-path.
func TestNotifications_AdvertisedPath(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--advertise-notification-path"))
	defer env.Cleanup(t)
	// Without a built UI /ui/health answers 503, with the manifest.
	_, body, err := harness.NewClientNoAuth(env.Daemon.BaseURL()).GetJSON("/ui/health", nil)
	var manifest map[string]any
	if err != nil || json.Unmarshal(body, &manifest) != nil {
		t.Fatalf("/ui/health: %v %s", err, body)
	}
	if manifest["notification_path"] != "/v1/notifications/subscribe" {
		t.Fatalf("manifest = %v", manifest)
	}
	if _, ok := manifest["ws_paths"]; ok {
		t.Fatalf("ws_paths advertised: %v", manifest)
	}
}
