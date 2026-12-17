// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type scheduleView struct {
	ID          string     `json:"id"`
	AgentID     string     `json:"agent_id"`
	Enabled     bool       `json:"enabled"`
	NextRunAt   *time.Time `json:"next_run_at"`
	LastFiredAt *time.Time `json:"last_fired_at"`
}

// wakeFrame is the data of an agent.wake frame: a Standard Webhooks envelope
// around a snake_case ProtoJSON AgentWake.
type wakeFrame struct {
	Type string `json:"type"`
	Data struct {
		WakeID     string `json:"wake_id"`
		AgentID    string `json:"agent_id"`
		ScheduleID string `json:"schedule_id"`
		Reason     string `json:"reason"`
		Prompt     string `json:"prompt"`
	} `json:"data"`
}

// openWakeStream reads agent.wake frames from path until the test ends.
func openWakeStream(t *testing.T, baseURL, token, path, lastEventID string) <-chan wakeFrame {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		resp.Body.Close()
		t.Fatalf("GET %s: %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	out := make(chan wakeFrame, 16)
	go func() {
		defer resp.Body.Close()
		r := bufio.NewReader(resp.Body)
		var id, event, data string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case line == "" && event != "":
				var f wakeFrame
				if err := json.Unmarshal([]byte(data), &f); err != nil || event != "agent.wake" || f.Type != "agent.wake" || f.Data.WakeID != id {
					t.Errorf("bad frame id=%q event=%q data=%s: %v", id, event, data, err)
				}
				out <- f
				id, event, data = "", "", ""
			case strings.HasPrefix(line, "id: "):
				id = line[4:]
			case strings.HasPrefix(line, "event: "):
				event = line[7:]
			case strings.HasPrefix(line, "data: "):
				data = line[6:]
			}
		}
	}()
	return out
}

func nextWake(t *testing.T, ch <-chan wakeFrame, within time.Duration) wakeFrame {
	t.Helper()
	select {
	case f := <-ch:
		return f
	case <-time.After(within):
		t.Fatal("no wake")
	}
	return wakeFrame{}
}

func TestSchedules_WakeStreamAndHiveSwitch(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--schedule-tick-interval=100ms", "--wake-keepalive=500ms"))
	defer env.Cleanup(t)
	env.Hive.AddAgent(harness.HiveAgentWithRoles{HiveAgent: harness.HiveAgent{
		ID: "agt_off", Name: "agt_off", Switch: &harness.HiveAgentSwitch{Enabled: false, Step: "off"},
	}})
	token := env.Daemon.SignJWT("e2e-agent-a", "e2e-agent-a", "Agent A", "agent")
	agent := harness.NewClient(env.Daemon.BaseURL(), token)

	var sc scheduleView
	expect(t, agent, http.StatusCreated, "POST", "/v1/schedules", map[string]any{
		"name": "heartbeat", "interval": "1s", "prompt": "check your queue",
	}, &sc)
	if sc.AgentID != "e2e-agent-a" || !sc.Enabled || sc.NextRunAt == nil {
		t.Fatalf("created %+v", sc)
	}
	stream := openWakeStream(t, env.Daemon.BaseURL(), token, "/v1/agents/me/wakes/stream", "")
	w := nextWake(t, stream, 10*time.Second)
	if w.Data.Reason != "schedule" || w.Data.ScheduleID != sc.ID || w.Data.Prompt != "check your queue" || w.Data.AgentID != "e2e-agent-a" {
		t.Fatalf("wake %+v", w)
	}
	expect(t, agent, http.StatusNoContent, "POST", "/v1/wakes/"+w.Data.WakeID+"/ack", nil, nil)
	expect(t, agent, http.StatusNoContent, "POST", "/v1/wakes/"+w.Data.WakeID+"/ack", nil, nil)
	next := nextWake(t, stream, 10*time.Second)
	if next.Data.WakeID == w.Data.WakeID || next.Data.ScheduleID != sc.ID {
		t.Fatalf("second wake %+v", next)
	}
	expect(t, agent, http.StatusNoContent, "DELETE", "/v1/schedules/"+sc.ID, nil, nil)

	// A one-shot fires once and disables itself.
	var once scheduleView
	expect(t, agent, http.StatusCreated, "POST", "/v1/schedules", map[string]any{
		"name": "once", "run_at": time.Now().UTC().Format(time.RFC3339Nano), "prompt": "once",
	}, &once)
	for {
		f := nextWake(t, stream, 10*time.Second)
		if f.Data.ScheduleID == once.ID {
			break
		}
	}
	eventually(t, "the one-shot to disable itself", func() bool {
		var got scheduleView
		expect(t, agent, http.StatusOK, "GET", "/v1/schedules/"+once.ID, nil, &got)
		return !got.Enabled && got.NextRunAt == nil && got.LastFiredAt != nil
	})

	// An agent switched off in Hive is not woken.
	var off scheduleView
	expect(t, agent, http.StatusCreated, "POST", "/v1/schedules", map[string]any{"agent_id": "agt_off", "interval": "1s"}, &off)
	offStream := openWakeStream(t, env.Daemon.BaseURL(), token, "/v1/agents/agt_off/wakes/stream", "")
	select {
	case f := <-offStream:
		t.Fatalf("switched-off agent woken: %+v", f)
	case <-time.After(2500 * time.Millisecond):
	}
	var got scheduleView
	expect(t, agent, http.StatusOK, "GET", "/v1/schedules/"+off.ID, nil, &got)
	if got.LastFiredAt != nil || got.NextRunAt == nil {
		t.Fatalf("suppressed schedule %+v", got)
	}
}
