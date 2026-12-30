// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"google.golang.org/protobuf/types/known/structpb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/schedules"
)

const schedulesPolicy = `{"flow": [
	{"project": "*", "principals": ["boss"], "capabilities": ["*"]},
	{"project": "*", "principals": ["reader"], "capabilities": ["schedule:read"]},
	{"project": "*", "principals": ["writer"], "capabilities": ["schedule:write"]},
	{"project": "*", "principals": ["lead"], "capabilities": ["agent:schedule"]},
	{"project": "*", "principals": ["waker"], "capabilities": ["agent:wake"]},
	{"project": "alpha", "principals": ["scoped-waker"], "capabilities": ["agent:wake"]},
	{"project": "*", "principals": ["agent-a", "agent-b"], "capabilities": ["work_item:read"]}
]}`

type schedulesEnv struct {
	t     *testing.T
	srv   *httptest.Server
	svc   *schedules.Service
	store domain.Store
}

func newSchedulesEnv(t *testing.T) *schedulesEnv {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(schedulesPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pol.Close)
	svc := schedules.New(schedules.Config{Evaluators: evaluators.New(), Store: store, Items: scheduleWorkItems{Store: store}})
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	registerScheduleRoutes(api, mux, svc, NewAuthzService(store, pol), 50*time.Millisecond)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user := r.Header.Get("X-Test-User"); user != "" {
			r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Subject: user, Username: user, AuthMethod: "key"}))
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(svc.Hub().Close) // before srv.Close, so streams end
	return &schedulesEnv{t: t, srv: srv, svc: svc, store: store}
}

func (e *schedulesEnv) do(user string, status int, method, path string, body any) map[string]any {
	e.t.Helper()
	var r *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		r = strings.NewReader(string(b))
	} else {
		r = strings.NewReader("")
	}
	req, err := http.NewRequest(method, e.srv.URL+path, r)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", user)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != status {
		e.t.Fatalf("%s %s as %s: status %d, want %d: %v", method, path, user, resp.StatusCode, status, out)
	}
	return out
}

func listIDs(out map[string]any) []string {
	ids := []string{}
	for _, s := range out["schedules"].([]any) {
		ids = append(ids, s.(map[string]any)["id"].(string))
	}
	return ids
}

func TestScheduleRoutes(t *testing.T) {
	e := newSchedulesEnv(t)

	mine := e.do("agent-a", 201, "POST", "/v1/schedules", obj{"name": "pulse", "interval": "90s", "prompt": "check in", "labels": obj{"k": "v"}})
	id := mine["id"].(string)
	if mine["agent_id"] != "agent-a" || mine["created_by"] != "agent-a" || mine["interval"] != "90s" || mine["enabled"] != true ||
		mine["next_run_at"] == nil || !strings.HasPrefix(id, "sch_") {
		t.Fatalf("created = %v", mine)
	}
	// Others' schedules, projects, instances and webhooks take a capability.
	e.do("agent-a", 403, "POST", "/v1/schedules", obj{"agent_id": "agent-b", "interval": "1m"})
	e.do("agent-a", 403, "POST", "/v1/schedules", obj{"project_id": "prj_x", "interval": "1m"})
	e.do("agent-a", 403, "POST", "/v1/schedules", obj{"instance_id": "ins_x", "interval": "1m"})
	e.do("agent-a", 403, "POST", "/v1/schedules", obj{"target": "https://hooks.example/x", "interval": "1m"})
	e.do("reader", 403, "POST", "/v1/schedules", obj{"agent_id": "agent-b", "interval": "1m"})
	theirs := e.do("writer", 201, "POST", "/v1/schedules", obj{"agent_id": "agent-b", "cron_expr": "0 9 * * 1-5", "project_id": "prj_x"})
	e.do("lead", 201, "POST", "/v1/schedules", obj{"agent_id": "agent-b", "run_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "enabled": false})
	// A webhook target needs the signing secret, which this server lacks.
	e.do("boss", 400, "POST", "/v1/schedules", obj{"target": "https://hooks.example/x", "interval": "1m"})

	for name, body := range map[string]obj{
		"no timing":   {"name": "x"},
		"two timings": {"interval": "1m", "cron_expr": "* * * * *"},
		"bad cron":    {"cron_expr": "61 * * * *"},
		"six fields":  {"cron_expr": "0 0 * * * *"},
		"bad every":   {"interval": "soon"},
		"too short":   {"interval": "10ms"},
	} {
		if out := e.do("agent-a", 400, "POST", "/v1/schedules", body); out["detail"] == nil {
			t.Errorf("%s: %v", name, out)
		}
	}

	if got := listIDs(e.do("agent-a", 200, "GET", "/v1/schedules", nil)); len(got) != 1 || got[0] != id {
		t.Errorf("agent-a sees %v", got)
	}
	if got := listIDs(e.do("agent-b", 200, "GET", "/v1/schedules", nil)); len(got) != 2 {
		t.Errorf("agent-b sees %v", got)
	}
	if got := listIDs(e.do("reader", 200, "GET", "/v1/schedules", nil)); len(got) != 3 {
		t.Errorf("reader sees %v", got)
	}
	if got := listIDs(e.do("reader", 200, "GET", "/v1/schedules?agent_id=agent-b&enabled=true", nil)); len(got) != 1 || got[0] != theirs["id"] {
		t.Errorf("reader filtered sees %v", got)
	}
	if got := listIDs(e.do("reader", 200, "GET", "/v1/schedules?project_id=prj_x", nil)); len(got) != 1 {
		t.Errorf("by project: %v", got)
	}
	e.do("agent-a", 404, "GET", "/v1/schedules/"+theirs["id"].(string), nil)
	e.do("reader", 200, "GET", "/v1/schedules/"+theirs["id"].(string), nil)
	e.do("reader", 403, "PATCH", "/v1/schedules/"+theirs["id"].(string), obj{"enabled": false})

	// Setting a timing field replaces the timing.
	upd := e.do("agent-a", 200, "PATCH", "/v1/schedules/"+id, obj{"cron_expr": "*/5 * * * *", "labels": obj{}})
	if upd["cron_expr"] != "*/5 * * * *" || upd["interval"] != nil || upd["labels"] != nil || upd["prompt"] != "check in" {
		t.Errorf("updated = %v", upd)
	}
	off := e.do("agent-a", 200, "PATCH", "/v1/schedules/"+id, obj{"enabled": false})
	if off["enabled"] != false || off["next_run_at"] != nil {
		t.Errorf("disabled = %v", off)
	}
	on := e.do("agent-a", 200, "PATCH", "/v1/schedules/"+id, obj{"enabled": true})
	if on["next_run_at"] == nil {
		t.Errorf("enabled again = %v", on)
	}
	// Handing one's schedule to another agent is escalation.
	e.do("agent-a", 403, "PATCH", "/v1/schedules/"+id, obj{"agent_id": "agent-b"})
	e.do("agent-a", 400, "PATCH", "/v1/schedules/"+id, obj{"interval": "1m", "cron_expr": "* * * * *"})

	e.do("agent-b", 404, "DELETE", "/v1/schedules/"+id, nil)
	e.do("agent-a", 204, "DELETE", "/v1/schedules/"+id, nil)
	e.do("agent-a", 404, "GET", "/v1/schedules/"+id, nil)
}

// sseEvent is one server-sent event; comments are collected apart.
type sseEvent struct{ id, event, data string }

type sseStream struct {
	resp     *http.Response
	events   chan sseEvent
	comments chan string
}

func (e *schedulesEnv) stream(user, path, lastEventID string, status int) *sseStream {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.srv.URL+path, nil)
	req.Header.Set("X-Test-User", user)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	if resp.StatusCode != status {
		e.t.Fatalf("GET %s as %s: %d, want %d", path, user, resp.StatusCode, status)
	}
	if status != http.StatusOK {
		resp.Body.Close()
		return nil
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		e.t.Fatalf("content type %q", ct)
	}
	s := &sseStream{resp: resp, events: make(chan sseEvent, 16), comments: make(chan string, 64)}
	go func() {
		defer resp.Body.Close()
		r := bufio.NewReader(resp.Body)
		var ev sseEvent
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case line == "":
				if ev.event != "" {
					s.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, ":"):
				select {
				case s.comments <- strings.TrimSpace(line[1:]):
				default:
				}
			case strings.HasPrefix(line, "id: "):
				ev.id = line[4:]
			case strings.HasPrefix(line, "event: "):
				ev.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				ev.data = line[6:]
			}
		}
	}()
	return s
}

func (s *sseStream) next(t *testing.T) (sseEvent, *flowv1.AgentWake) {
	t.Helper()
	select {
	case ev := <-s.events:
		var w flowv1.AgentWake
		ty, _, err := wire.UnmarshalStandardWebhook([]byte(ev.data), &w)
		if err != nil || ty != "agent.wake" || ev.event != "agent.wake" || ev.id != w.GetWakeId() {
			t.Fatalf("frame %+v: %q %v", ev, ty, err)
		}
		return ev, &w
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return sseEvent{}, nil
}

func (s *sseStream) none(t *testing.T) {
	t.Helper()
	select {
	case ev := <-s.events:
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}
}

// agent:wake lets a caller wake other agents, and do nothing else with their
// wakes or schedules.
func TestAgentWakeCapability(t *testing.T) {
	e := newSchedulesEnv(t)
	wake := obj{"agent_id": "agent-b", "prompt": "the request is finished"}
	for _, user := range []string{"waker", "writer", "lead", "boss"} {
		if w := e.do(user, 201, "POST", "/v1/wakes", wake); w["agent_id"] != "agent-b" {
			t.Errorf("wake by %s = %v", user, w)
		}
	}
	for _, user := range []string{"agent-a", "reader", "scoped-waker"} {
		e.do(user, 403, "POST", "/v1/wakes", wake)
	}

	id := e.do("agent-b", 201, "POST", "/v1/schedules", obj{"interval": "1h", "prompt": "x"})["id"].(string)
	e.do("waker", 403, "POST", "/v1/schedules", obj{"agent_id": "agent-b", "interval": "1h"})
	e.do("waker", 404, "GET", "/v1/schedules/"+id, nil) // hidden
	e.do("waker", 404, "PATCH", "/v1/schedules/"+id, obj{"prompt": "y"})
	e.do("waker", 404, "DELETE", "/v1/schedules/"+id, nil)
	w := e.do("waker", 201, "POST", "/v1/wakes", wake)["wake_id"].(string)
	e.do("waker", 403, "POST", "/v1/wakes/"+w+"/ack", nil)
	e.do("waker", 403, "GET", "/v1/agents/agent-b/wakes/stream", nil)
}

func TestWakeStream(t *testing.T) {
	e := newSchedulesEnv(t)
	first := e.do("agent-a", 201, "POST", "/v1/wakes", obj{"prompt": "one", "name": "first"})
	if first["agent_id"] != "agent-a" || first["reason"] != "manual" || !strings.HasPrefix(first["wake_id"].(string), "wak_") {
		t.Fatalf("wake = %v", first)
	}
	e.do("agent-a", 403, "POST", "/v1/wakes", obj{"agent_id": "agent-b"})
	e.do("writer", 201, "POST", "/v1/wakes", obj{"agent_id": "agent-b", "reason": "mention", "prompt": "ignored"})

	s := e.stream("agent-a", "/v1/agents/me/wakes/stream", "", 200)
	if c := <-s.comments; c != "connected" {
		t.Fatalf("first comment %q", c)
	}
	_, w := s.next(t) // replayed
	if w.GetWakeId() != first["wake_id"] || w.GetPrompt() != "one" || w.GetReason() != "manual" {
		t.Fatalf("replayed %v", w)
	}
	s.none(t)

	// Live: a wake queued while connected arrives at once.
	second, err := e.svc.EnqueueWake(context.Background(), &flowv1.AgentWake{AgentId: "agent-a", Prompt: "two"})
	if err != nil {
		t.Fatal(err)
	}
	if _, w := s.next(t); w.GetWakeId() != second.WakeID {
		t.Fatalf("live %v", w)
	}
	for c := range s.comments {
		if c == "keepalive" {
			break
		}
	}

	// Resuming after the first wake replays only the second.
	again := e.stream("agent-a", "/v1/agents/agent-a/wakes/stream", first["wake_id"].(string), 200)
	if _, w := again.next(t); w.GetWakeId() != second.WakeID {
		t.Fatalf("resumed %v", w)
	}
	again.none(t)

	// Acks are idempotent and limited to the owner (or schedule:write).
	e.do("agent-b", 403, "POST", "/v1/wakes/"+first["wake_id"].(string)+"/ack", nil)
	e.do("agent-a", 204, "POST", "/v1/wakes/"+first["wake_id"].(string)+"/ack", nil)
	e.do("agent-a", 204, "POST", "/v1/wakes/"+first["wake_id"].(string)+"/ack", nil)
	e.do("agent-a", 404, "POST", "/v1/wakes/wak_none/ack", nil)
	e.do("writer", 204, "POST", "/v1/wakes/"+second.WakeID+"/ack", nil)
	fresh := e.stream("agent-a", "/v1/wakes/stream", "", 200)
	fresh.none(t)

	// Other agents' streams take schedule:read.
	e.stream("agent-a", "/v1/agents/agent-b/wakes/stream", "", 403)
	e.stream("agent-a", "/v1/wakes/stream?agent_id=agent-b", "", 403)
	theirs := e.stream("reader", "/v1/agents/agent-b/wakes/stream", "", 200)
	if _, w := theirs.next(t); w.GetReason() != "mention" || w.GetPrompt() != "" {
		t.Fatalf("mention wake %v", w)
	}
	e.stream("", "/v1/wakes/stream", "", 400)
}

// A review that is over does not reach the agent when its stream opens.
func TestWakeStream_DropsReviewThatIsOver(t *testing.T) {
	e := newSchedulesEnv(t)
	ctx := context.Background()
	wctx, err := structpb.NewStruct(map[string]any{"event": domain.WorkWakeReview, "work_item_id": "wi_gone", "step_id": "stp_review"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.EnqueueWorkWake(ctx, &flowv1.AgentWake{AgentId: "agent-a", Prompt: "review", Context: wctx}); err != nil {
		t.Fatal(err)
	}
	other, err := e.svc.EnqueueWake(ctx, &flowv1.AgentWake{AgentId: "agent-a", Prompt: "other"})
	if err != nil {
		t.Fatal(err)
	}
	s := e.stream("agent-a", "/v1/agents/me/wakes/stream", "", 200)
	if _, w := s.next(t); w.GetWakeId() != other.WakeID {
		t.Fatalf("first wake = %v, want %s", w, other.WakeID)
	}
	s.none(t)
}
