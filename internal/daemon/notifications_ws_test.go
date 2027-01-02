// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/coder/websocket"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/workflow"
)

var leadIdentity = flowauth.Identity{Subject: "flow-lead", Username: "flow-lead", AuthMethod: "key"}

// notifyEnv serves the notification stream over newActionEnv's data, with
// the store wrapped so that changes made through it are notified.
type notifyEnv struct {
	*actionEnv
	ns  *notifications.Store
	svc *workflow.Service
	srv *httptest.Server
}

func newNotifyEnv(t *testing.T) *notifyEnv {
	t.Helper()
	e := newActionEnv(t, nil)
	ctx := context.Background()
	// A gate refusing self-approval, in alpha.
	if err := e.store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_nsa", Key: "nsa", Name: "no-self", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_nsa_work", TemplateID: "tpl_nsa", Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_nsa_gate", TemplateID: "tpl_nsa", Key: "gate", Name: "Review", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: "reviewers", NoSelfApproval: true}},
			{ID: "stp_nsa_done", TemplateID: "tpl_nsa", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_nsa_submit", TemplateID: "tpl_nsa", Key: "submit", FromStepID: "stp_nsa_work", ToStepID: "stp_nsa_gate"},
			{ID: "trn_nsa_pass", TemplateID: "tpl_nsa", Key: "pass", FromStepID: "stp_nsa_gate", ToStepID: "stp_nsa_done"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_nsa", TemplateID: "tpl_nsa", TemplateVersion: 1,
		TeamID: "tm_1", ProjectID: "prj_alpha", Name: "nsa", Status: domain.InstanceStatusActive}); err != nil {
		t.Fatal(err)
	}
	ns := notifications.WrapStore(e.store)
	svc := workflow.New(ns, nil, evaluators.New())
	a := &notificationAPI{store: ns, svc: svc, authz: e.authz, hub: ns.Hub(), minInterval: 10 * time.Millisecond}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+NotificationPath, a.subscribe)
	ids := map[string]flowauth.Identity{"ann": annIdentity, "flow-lead": leadIdentity}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := ids[r.Header.Get("X-Test-User")]; ok {
			r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), id))
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(ns.Hub().Close)
	return &notifyEnv{actionEnv: e, ns: ns, svc: svc, srv: srv}
}

// badgeOf returns the caller's action count as GET /v1/me/action-summary
// reports it.
func (e *notifyEnv) badgeOf(id flowauth.Identity) int {
	e.t.Helper()
	status, body := e.do(&id, http.MethodGet, "/v1/me/action-summary", "")
	if status != http.StatusOK {
		e.t.Fatalf("action summary: %d %s", status, body)
	}
	var sum flowv1.ActionSummary
	if err := wire.Unmarshal(body, &sum); err != nil {
		e.t.Fatal(err)
	}
	return int(sum.GetTotalCount())
}

// wsClient reads a stream's frames in the background.
type wsClient struct {
	t      *testing.T
	conn   *websocket.Conn
	frames chan map[string]any
	err    error
	done   chan struct{}
}

func (e *notifyEnv) dial(user, query string) *wsClient {
	e.t.Helper()
	c, status, err := e.dialRaw(user, query)
	if err != nil {
		e.t.Fatalf("dial %s?%s: status %d: %v", user, query, status, err)
	}
	return c
}

func (e *notifyEnv) dialRaw(user, query string) (*wsClient, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := http.Header{}
	if user != "" {
		h.Set("X-Test-User", user)
	}
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.srv.URL, "http")+NotificationPath+"?"+query,
		&websocket.DialOptions{HTTPHeader: h})
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}
	if err != nil {
		return nil, status, err
	}
	c := &wsClient{t: e.t, conn: conn, frames: make(chan map[string]any, 64), done: make(chan struct{})}
	go func() {
		defer close(c.done)
		defer close(c.frames)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				c.err = err
				return
			}
			var f map[string]any
			if err := json.Unmarshal(data, &f); err != nil {
				c.err = err
				return
			}
			c.frames <- f
		}
	}()
	e.t.Cleanup(func() { _ = conn.CloseNow() })
	return c, status, nil
}

// next returns the next frame other than a ping.
func (c *wsClient) next() map[string]any {
	c.t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				c.t.Fatalf("stream closed: %v", c.err)
			}
			if f["type"] == "ping" {
				continue
			}
			return f
		case <-timeout:
			c.t.Fatal("no frame within 5s")
		}
	}
}

// quiet fails when a frame other than a ping arrives within d.
func (c *wsClient) quiet(d time.Duration) {
	c.t.Helper()
	timeout := time.After(d)
	for {
		select {
		case f, ok := <-c.frames:
			if !ok {
				c.t.Fatalf("stream closed: %v", c.err)
			}
			if f["type"] != "ping" {
				c.t.Fatalf("unexpected frame %v", f)
			}
		case <-timeout:
			return
		}
	}
}

func expectBadge(t *testing.T, f map[string]any, want int) {
	t.Helper()
	if f["type"] != "badge" || f["count"] != float64(want) {
		t.Fatalf("want badge %d, got %v", want, f)
	}
}

func expectNotificationFrame(t *testing.T, f map[string]any, channel, action string) string {
	t.Helper()
	id, _ := f["id"].(string)
	md, _ := f["metadata"].(map[string]any)
	if _, err := strconv.ParseInt(id, 10, 64); err != nil || f["type"] != nil || f["channel"] != channel || f["urgency"] != "active" ||
		md["action"] != action || md["work_item_id"] != channel {
		t.Fatalf("want %s notification on %s, got %v", action, channel, f)
	}
	if _, err := time.Parse(time.RFC3339Nano, f["sent_at"].(string)); err != nil {
		t.Fatalf("sent_at: %v", err)
	}
	return id
}

func expectDismissFrame(t *testing.T, f map[string]any, channel string) string {
	t.Helper()
	upTo, _ := f["up_to_id"].(string)
	if _, err := strconv.ParseInt(upTo, 10, 64); err != nil || f["type"] != "dismiss" || f["channel"] != channel {
		t.Fatalf("want dismiss on %s, got %v", channel, f)
	}
	return upTo
}

func TestNotificationStreamAssignAndComplete(t *testing.T) {
	e := newNotifyEnv(t)
	ctx := context.Background()
	n0 := e.badgeOf(annIdentity)
	ann := e.dial("ann", "since=0&ping_interval=60s&pong_timeout=150s&dismiss=true")
	expectBadge(t, ann.next(), n0)

	if err := e.ns.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_n1", InstanceID: "ins_ha", Title: "Sign it",
		CurrentStepID: "stp_ha_open", AssignedAgentID: "ann", Priority: domain.PriorityHigh}); err != nil {
		t.Fatal(err)
	}
	f := ann.next()
	id := expectNotificationFrame(t, f, "wi_n1", "assigned")
	if f["title"] != "Sign it" || f["route"] != "/flow/work-items/wi_n1?project_id=prj_alpha" || f["body"] != "Assigned to you · Open" {
		t.Fatalf("notification = %v", f)
	}
	expectBadge(t, ann.next(), n0+1)

	// bob's item is not ann's business.
	if err := e.ns.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_n2", InstanceID: "ins_ha", Title: "Bob's",
		CurrentStepID: "stp_ha_open", AssignedAgentID: "bob", Priority: domain.PriorityLow}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_n1", TransitionID: "trn_ha_complete", CallerIDs: []string{"ann"}}); err != nil {
		t.Fatal(err)
	}
	if upTo := expectDismissFrame(t, ann.next(), "wi_n1"); upTo != id {
		t.Fatalf("up_to_id = %s, want %s", upTo, id)
	}
	expectBadge(t, ann.next(), n0)
	ann.quiet(100 * time.Millisecond)

	// Reconnecting after the notification replays the dismiss (not bob's).
	again := e.dial("ann", "since="+id+"&dismiss=true")
	expectDismissFrame(t, again.next(), "wi_n1")
	expectBadge(t, again.next(), n0)
	again.quiet(100 * time.Millisecond)

	// Last-Event-ID works as since; dismiss frames are opt-in.
	ctx2, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx2, "ws"+strings.TrimPrefix(e.srv.URL, "http")+NotificationPath,
		&websocket.DialOptions{HTTPHeader: http.Header{"X-Test-User": {"ann"}, "Last-Event-ID": {id}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	_, data, err := conn.Read(ctx2)
	if err != nil || !strings.Contains(string(data), `"type":"badge"`) {
		t.Fatalf("Last-Event-ID without dismiss: %s, %v", data, err)
	}

	// A fresh client sees no dismissed history.
	fresh := e.dial("ann", "since=0&dismiss=true")
	expectBadge(t, fresh.next(), n0)
	fresh.quiet(100 * time.Millisecond)
}

// Without dismiss=true the dismiss frame is withheld but the badge still
// follows the caller's action count.
func TestNotificationStreamBadgeWithoutDismiss(t *testing.T) {
	e := newNotifyEnv(t)
	ctx := context.Background()
	n0 := e.badgeOf(annIdentity)
	ann := e.dial("ann", "since=0&dismiss=false")
	expectBadge(t, ann.next(), n0)

	if err := e.ns.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_nd", InstanceID: "ins_ha", Title: "Sign it",
		CurrentStepID: "stp_ha_open", AssignedAgentID: "ann", Priority: domain.PriorityHigh}); err != nil {
		t.Fatal(err)
	}
	expectNotificationFrame(t, ann.next(), "wi_nd", "assigned")
	expectBadge(t, ann.next(), n0+1)

	if _, err := e.svc.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_nd", TransitionID: "trn_ha_complete", CallerIDs: []string{"ann"}}); err != nil {
		t.Fatal(err)
	}
	expectBadge(t, ann.next(), n0)
	ann.quiet(100 * time.Millisecond)
}

// A blocked item leaves the badge without notifying its assignee, and comes back
// when its due time comes near, when that time changes and when it is unblocked.
func TestNotificationStreamBlocked(t *testing.T) {
	e := newNotifyEnv(t)
	ctx := context.Background()
	n0 := e.badgeOf(annIdentity)
	ann := e.dial("ann", "since=0&dismiss=true")
	expectBadge(t, ann.next(), n0)
	if err := e.ns.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_b", InstanceID: "ins_ha", Title: "Sign it",
		CurrentStepID: "stp_ha_open", AssignedAgentID: "ann", Priority: domain.PriorityHigh}); err != nil {
		t.Fatal(err)
	}
	expectNotificationFrame(t, ann.next(), "wi_b", "assigned")
	expectBadge(t, ann.next(), n0+1)

	move := func(key string) {
		t.Helper()
		if _, err := e.svc.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_b", TransitionID: key, Reason: "waits"}); err != nil {
			t.Fatal(err)
		}
	}
	due := func(d time.Duration) {
		t.Helper()
		patch := map[string]json.RawMessage{"due_at": json.RawMessage(`"` + time.Now().Add(d).UTC().Format(time.RFC3339Nano) + `"`)}
		if _, err := e.ns.PatchWorkItem(ctx, "wi_b", &domain.WorkItemPatch{FieldsPatch: patch}); err != nil {
			t.Fatal(err)
		}
	}
	move("block")
	expectDismissFrame(t, ann.next(), "wi_b")
	expectBadge(t, ann.next(), n0)
	ann.quiet(100 * time.Millisecond)

	due(time.Hour)
	expectBadge(t, ann.next(), n0+1)
	due(24*time.Hour + 1500*time.Millisecond)
	expectBadge(t, ann.next(), n0)
	expectBadge(t, ann.next(), n0+1) // the timer, a day before it is due

	due(72 * time.Hour)
	expectBadge(t, ann.next(), n0)
	move("unblock")
	expectNotificationFrame(t, ann.next(), "wi_b", "assigned")
	expectBadge(t, ann.next(), n0+1)

	// Nearly due and blocked, it has no notification left to dismiss.
	move("block")
	expectDismissFrame(t, ann.next(), "wi_b")
	expectBadge(t, ann.next(), n0)
	due(time.Hour)
	expectBadge(t, ann.next(), n0+1)
	move("complete_blocked")
	expectBadge(t, ann.next(), n0)
}

func TestNotificationStreamReplaysActive(t *testing.T) {
	e := newNotifyEnv(t)
	ctx := context.Background()
	if err := e.ns.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_r1", InstanceID: "ins_ha", Title: "Pending",
		CurrentStepID: "stp_ha_open", AssignedAgentID: "sub-ann", Priority: domain.PriorityHigh}); err != nil {
		t.Fatal(err)
	}
	ann := e.dial("ann", "")
	expectNotificationFrame(t, ann.next(), "wi_r1", "assigned")
	expectBadge(t, ann.next(), e.badgeOf(annIdentity))
}

func TestNotificationStreamGateRole(t *testing.T) {
	e := newNotifyEnv(t)
	ctx := context.Background()
	n0 := e.badgeOf(annIdentity)
	ann := e.dial("ann", "dismiss=true")
	expectBadge(t, ann.next(), n0)
	lead := e.dial("flow-lead", "")
	expectBadge(t, lead.next(), e.badgeOf(leadIdentity))

	submit := func(id, inst, from, tr string, fields string) {
		t.Helper()
		w := &domain.WorkItem{ID: id, InstanceID: inst, Title: id, CurrentStepID: from, Priority: domain.PriorityNormal}
		if fields != "" {
			w.Fields = json.RawMessage(fields)
		}
		if err := e.ns.CreateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: id, TransitionID: tr, CallerIDs: []string{"dev"}}); err != nil {
			t.Fatal(err)
		}
	}
	// ann may only read beta, and requested wi_g_self herself: neither is
	// for her.
	submit("wi_g_beta", "ins_rev_beta", "stp_rev_work", "trn_rev_submit", "")
	submit("wi_g_self", "ins_nsa", "stp_nsa_work", "trn_nsa_submit", `{"requester":"ann"}`)
	submit("wi_g", "ins_rev", "stp_rev_work", "trn_rev_submit", "")
	expectNotificationFrame(t, ann.next(), "wi_g", "approval")
	expectBadge(t, ann.next(), n0+1)

	// A reconnecting reviewer gets the open gate again.
	replay := e.dial("ann", "since=0")
	expectNotificationFrame(t, replay.next(), "wi_g", "approval")
	expectBadge(t, replay.next(), n0+1)

	if _, err := e.svc.ApproveItem(ctx, workflow.ApproveRequest{WorkItemID: "wi_g", AgentID: "ann", CallerID: "ann",
		AuthMethod: "oidc", Groups: []string{"reviewers"}}); err != nil {
		t.Fatal(err)
	}
	// A dismiss for ann as the approver, one as the item left the gate, and
	// badge frames (one may come between them) ending at n0.
	dismisses, badge := 0, -1
	for dismisses < 2 || badge != n0 {
		f := ann.next()
		switch f["type"] {
		case "dismiss":
			expectDismissFrame(t, f, "wi_g")
			dismisses++
		case "badge":
			badge = int(f["count"].(float64))
		default:
			t.Fatalf("unexpected frame %v", f)
		}
	}
	ann.quiet(100 * time.Millisecond)

	// Without the reviewers role (and Hive) flow-lead is never notified,
	// and without dismiss=true gets no dismiss frames.
	lead.quiet(100 * time.Millisecond)
}

func TestNotificationStreamKeepalive(t *testing.T) {
	e := newNotifyEnv(t)
	// The pong timeout is long enough for a busy machine to answer in time.
	const pongTimeout = 2 * time.Second
	c := e.dial("ann", "ping_interval=200ms&pong_timeout="+pongTimeout.String())
	expectBadge(t, c.next(), e.badgeOf(annIdentity))

	// Answering pings keeps the stream open for longer than the pong timeout.
	deadline := time.Now().Add(pongTimeout + 500*time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case f, ok := <-c.frames:
			if !ok {
				t.Fatalf("stream closed while answering pings: %v", c.err)
			}
			if f["type"] != "ping" {
				t.Fatalf("unexpected frame %v", f)
			}
			if err := c.conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"pong"}`)); err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no ping")
		}
	}

	// Silence closes it.
	select {
	case <-c.done:
	case <-time.After(15 * time.Second):
		t.Fatal("stream not closed after pong_timeout")
	}
	if status := websocket.CloseStatus(c.err); status != websocket.StatusPolicyViolation {
		t.Fatalf("close status = %v (%v)", status, c.err)
	}
}

// The badge and keepalive frames keep their exact bytes, and a client message
// that is not a pong neither ends the stream nor is answered.
func TestNotificationStreamBadgeAndPingBytes(t *testing.T) {
	e := newNotifyEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.srv.URL, "http")+NotificationPath+"?ping_interval=20ms&pong_timeout=5s",
		&websocket.DialOptions{HTTPHeader: http.Header{"X-Test-User": {"flow-lead"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	// expect reads up to the frame want; only frames that skip accepts may
	// come before it.
	expect := func(want string, skip func(string) bool) {
		t.Helper()
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("waiting for %s: %v", want, err)
			}
			if typ != websocket.MessageText {
				t.Fatalf("frame type = %v, want text", typ)
			}
			if string(data) == want {
				return
			}
			if !skip(string(data)) {
				t.Fatalf("frame = %s, want %s", data, want)
			}
		}
	}
	const ping = `{"type":"ping"}`
	none := func(string) bool { return false }

	expect(`{"type":"badge","count":0}`, none)
	expect(ping, none)
	for _, msg := range []string{`{"type":"pong"}`, `{"type":"later","x":1}`, `{"type":7}`, `not json`, ``} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
		expect(ping, none)
		expect(ping, none)
	}

	for i := 1; i <= 3; i++ {
		id := "wi_b" + strconv.Itoa(i)
		if err := e.ns.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_ha", Title: id,
			CurrentStepID: "stp_ha_open", AssignedAgentID: "flow-lead", Priority: domain.PriorityNormal}); err != nil {
			t.Fatal(err)
		}
		expect(`{"type":"badge","count":`+strconv.Itoa(i)+`}`, func(f string) bool {
			return f == ping || strings.Contains(f, `"channel":"`+id+`"`)
		})
	}
}

func TestNotificationStreamRefusals(t *testing.T) {
	e := newNotifyEnv(t)
	if _, status, err := e.dialRaw("", ""); err == nil || status != http.StatusUnauthorized {
		t.Fatalf("anonymous: status %d, %v", status, err)
	}
	for _, q := range []string{"since=x", "since=-1", "ping_interval=soon", "pong_timeout=0s", "dismiss=maybe"} {
		if _, status, err := e.dialRaw("ann", q); err == nil || status != http.StatusBadRequest {
			t.Errorf("%s: status %d, %v", q, status, err)
		}
	}
}

func TestNotificationStreamEndsWithHub(t *testing.T) {
	e := newNotifyEnv(t)
	c := e.dial("ann", "")
	expectBadge(t, c.next(), e.badgeOf(annIdentity))
	e.ns.Hub().Close()
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream not closed with the hub")
	}
	var ce websocket.CloseError
	if !errors.As(c.err, &ce) || ce.Code != websocket.StatusNormalClosure {
		t.Fatalf("close = %v", c.err)
	}
}
