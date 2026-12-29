// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/push"
	"github.com/Work-Fort/Flow/internal/pushwake"
)

const pushIssuer = "https://id.example.com"

var (
	annPerson = flowauth.Identity{Issuer: pushIssuer, Subject: "sub-ann", Username: "ann", AuthMethod: "oidc", Groups: []string{"reviewers"}}
	bobPerson = flowauth.Identity{Issuer: pushIssuer, Subject: "sub-bob", Username: "bob", AuthMethod: "oidc"}
)

// recordingSender is a push relay that accepts everything.
type recordingSender chan domain.PushRegistration

func (s recordingSender) Wake(_ context.Context, r domain.PushRegistration, _ string) error {
	s <- r
	return nil
}

type pushEnv struct {
	*notifyEnv
	dir   *syncDirectory
	wakes recordingSender
	cfg   *PushConfig
	api   *pushAPI
}

// syncDirectory is a directory that changes while it is read.
type syncDirectory struct {
	mu   sync.Mutex
	list []domain.Principal
}

func (d *syncDirectory) ListPrincipals(context.Context) ([]domain.Principal, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.list), nil
}

func (d *syncDirectory) enable(principal string, enabled bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.list {
		if d.list[i].Principal == principal {
			d.list[i].Enabled = enabled
		}
	}
}

func newPushEnv(t *testing.T) *pushEnv {
	t.Helper()
	e := &pushEnv{notifyEnv: newNotifyEnv(t), wakes: make(recordingSender, 16), dir: &syncDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-ann", Username: "ann", Enabled: true},
		{Kind: "user", Principal: "sub-bob", Username: "bob", Enabled: true},
	}}}
	e.svc.WithPrincipals(e.dir)
	up := push.NewUnifiedPush()
	e.cfg = &PushConfig{RelayOrigin: "https://push.example.com", Relay: e.wakes, UnifiedPush: up, Endpoints: up}
	e.mux = http.NewServeMux()
	notify := &notificationAPI{store: e.ns, svc: e.svc, authz: e.authz, hub: e.ns.Hub(), minInterval: 10 * time.Millisecond}
	e.api = registerPushRoutes(e.mux, notify, e.cfg)
	return e
}

func (e *pushEnv) dispatch() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	d := pushwake.New(pushwake.Config{Store: e.ns, Hub: e.ns.Hub(), Sender: e.cfg.sender, Eligible: e.api.eligible, Timing: pushwake.Timing{
		Poll: 50 * time.Millisecond, Coalesce: 100 * time.Millisecond, Interval: 10 * time.Millisecond,
	}})
	go func() { defer close(done); d.Run(ctx) }()
	e.t.Cleanup(func() { cancel(); <-done })
}

func (e *pushEnv) call(id flowauth.Identity, method, path, body string) (int, string) {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if id.Subject != "" {
		req = req.WithContext(flowauth.ContextWithIdentity(req.Context(), id))
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Header().Get("Cache-Control") != "no-store" {
		e.t.Errorf("%s %s: Cache-Control = %q", method, path, rec.Header().Get("Cache-Control"))
	}
	return rec.Code, rec.Body.String()
}

func relayBody(id, token string) string {
	return fmt.Sprintf(`{"relay":{"registration_id":%q,"generation":1,"wake_token":%q,"expires_at":%q,"device_label":"Pixel 9"}}`,
		id, token, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}

func (e *pushEnv) register(who flowauth.Identity, id string) {
	e.t.Helper()
	if status, body := e.call(who, http.MethodPost, "/v1/me/push-registrations", relayBody(id, "tok-"+id)); status != http.StatusCreated {
		e.t.Fatalf("register: %d %s", status, body)
	}
}

func (e *pushEnv) pull(who flowauth.Identity, query string) *flowv1.GetNotificationsResponse {
	e.t.Helper()
	status, body := e.call(who, http.MethodGet, "/v1/me/notifications?surface=mobile&"+query, "")
	var out flowv1.GetNotificationsResponse
	if status != http.StatusOK || wire.Unmarshal([]byte(body), &out) != nil {
		e.t.Fatalf("pull %s: %d %s", query, status, body)
	}
	return &out
}

func (e *pushEnv) item(id, instance, step, assignee string) {
	e.t.Helper()
	if err := e.ns.CreateWorkItem(context.Background(), &domain.WorkItem{ID: id, InstanceID: instance, Title: id, CurrentStepID: step,
		AssignedAgentID: assignee, Priority: domain.PriorityNormal}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *pushEnv) gateItem(id string) { e.item(id, "ins_rev", "stp_rev_gate", "") }

func (e *pushEnv) approve(id, who string) {
	e.t.Helper()
	if err := e.ns.RecordApproval(context.Background(), &domain.Approval{ID: "apr_" + id + who, WorkItemID: id, StepID: "stp_rev_gate",
		AgentID: who, Decision: domain.ApprovalDecisionApproved}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *pushEnv) wake() domain.PushRegistration {
	e.t.Helper()
	select {
	case r := <-e.wakes:
		return r
	case <-time.After(5 * time.Second):
		e.t.Fatal("no wake")
		return domain.PushRegistration{}
	}
}

func (e *pushEnv) noWake() {
	e.t.Helper()
	select {
	case r := <-e.wakes:
		e.t.Fatalf("unexpected wake of %s", r.ID)
	case <-time.After(400 * time.Millisecond):
	}
}

func shown(p *flowv1.GetNotificationsResponse) (out []string) {
	for _, n := range p.GetNotifications() {
		out = append(out, n.GetChannel())
	}
	return out
}

func dismissed(p *flowv1.GetNotificationsResponse) map[string]int64 {
	out := map[string]int64{}
	for _, d := range p.GetDismissals() {
		out[d.GetChannel()], _ = strconv.ParseInt(d.GetUpToId(), 10, 64)
	}
	return out
}

func TestPushRegistrations(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e := newPushEnv(t)
	const regs = "/v1/me/push-registrations"

	status, body := e.call(annPerson, http.MethodGet, "/v1/push/sender-info", "")
	key, err := e.ns.PushSenderKey(context.Background())
	var info flowv1.GetPushSenderInfoResponse
	if status != http.StatusOK || err != nil || wire.Unmarshal([]byte(body), &info) != nil {
		t.Fatalf("sender info: %d %s %v", status, body, err)
	}
	if x, _ := key.PublicX(); info.GetSenderPublicKeyJwk().GetX() != x || info.GetSenderKeyId() != key.ID || info.GetRelayOrigin() != "https://push.example.com" ||
		strings.Contains(body, key.Seed.Reveal()) {
		t.Fatalf("sender info: %s", body)
	}

	const secret = "s3cret-token"
	status, body = e.call(annPerson, http.MethodPost, regs, relayBody("reg-1", secret))
	var meta flowv1.PushRegistrationMetadata
	if status != http.StatusCreated || wire.Unmarshal([]byte(body), &meta) != nil || meta.GetRegistrationId() != "reg-1" || meta.GetGeneration() != 1 ||
		meta.GetTransport() != flowv1.PushTransport_PUSH_TRANSPORT_RELAY || meta.GetDeviceLabel() != "Pixel 9" || meta.GetExpiresAt() == nil || strings.Contains(body, secret) {
		t.Fatalf("register: %d %s", status, body)
	}
	// A literal public address needs no DNS. The same endpoint is one registration.
	endpoint := `{"unifiedpush":{"endpoint_url":"https://8.8.8.8/s3cret-path"}}`
	_, first := e.call(annPerson, http.MethodPost, regs, endpoint)
	status, again := e.call(annPerson, http.MethodPost, regs, endpoint)
	if status != http.StatusCreated || first != again || !strings.Contains(first, `up_`) || strings.Contains(first, "s3cret") {
		t.Fatalf("unifiedpush: %d %s, then %s", status, first, again)
	}
	status, body = e.call(annPerson, http.MethodGet, regs, "")
	var list flowv1.ListPushRegistrationsResponse
	if status != http.StatusOK || wire.Unmarshal([]byte(body), &list) != nil || len(list.GetRegistrations()) != 2 || strings.Contains(body, "s3cret") {
		t.Fatalf("list: %d %s", status, body)
	}

	// Everyone has only their own.
	if _, body = e.call(bobPerson, http.MethodGet, regs, ""); strings.Contains(body, "reg-1") {
		t.Fatalf("bob sees %s", body)
	}
	if status, _ = e.call(bobPerson, http.MethodDelete, regs+"/reg-1", ""); status != http.StatusNoContent {
		t.Fatalf("bob's delete: %d", status)
	}
	if _, body = e.call(annPerson, http.MethodGet, regs, ""); !strings.Contains(body, "reg-1") {
		t.Fatal("bob removed ann's registration")
	}
	for range 2 {
		if status, _ = e.call(annPerson, http.MethodDelete, regs+"/reg-1", ""); status != http.StatusNoContent {
			t.Fatalf("delete: %d", status)
		}
	}
	if _, body = e.call(annPerson, http.MethodGet, regs, ""); strings.Contains(body, "reg-1") {
		t.Fatalf("still there: %s", body)
	}

	expired := strings.Replace(relayBody("r", secret), time.Now().UTC().Format("2006"), "2001", 1)
	for _, bad := range []string{
		``, `[]`, `{}`, `{"relay":{}}`, expired, relayBody("a/b", secret), relayBody("r", "s3cret token"), relayBody("r", ""),
		`{"relay":{"wake_token":"s3cret-token"},"unifiedpush":{"endpoint_url":"https://8.8.8.8/s3cret"}}`, `{"relay":{"wake_token":{"s3cret":1}}}`,
		`{"unifiedpush":{"endpoint_url":"http://8.8.8.8/s3cret"}}`, `{"unifiedpush":{"endpoint_url":"https://127.0.0.1/s3cret"}}`,
		`{"unifiedpush":{"endpoint_url":"https://10.1.2.3/s3cret"}}`, `{"unifiedpush":{"endpoint_url":"https://localhost/s3cret"}}`,
		`{"unifiedpush":{"endpoint_url":"https://8.8.8.8/s3cret","device_label":"a\nb"}}`,
	} {
		if status, body = e.call(annPerson, http.MethodPost, regs, bad); status != http.StatusBadRequest || strings.Contains(body, "s3cret") {
			t.Errorf("%s: %d %s", bad, status, body)
		}
	}
	e.cfg.Relay = nil
	if status, _ = e.call(annPerson, http.MethodPost, regs, relayBody("r", secret)); status != http.StatusConflict {
		t.Errorf("relay off: %d", status)
	}
	if _, body = e.call(annPerson, http.MethodGet, "/v1/push/sender-info", ""); strings.Contains(body, "relay_origin") {
		t.Errorf("relay off: %s", body)
	}
	if strings.Contains(logs.String(), "s3cret") || strings.Contains(logs.String(), key.Seed.Reveal()) {
		t.Fatalf("logs have a secret: %s", logs.String())
	}
}

func TestPushRoutesArePersonsOnly(t *testing.T) {
	e := newPushEnv(t)
	with := func(f func(*flowauth.Identity)) flowauth.Identity { id := annPerson; f(&id); return id }
	e.dir.list = append(e.dir.list, domain.Principal{Kind: "user", Principal: "sub-gone", Username: "gone"},
		domain.Principal{Kind: "agent", Principal: "agt-1", Username: "bot", Enabled: true})
	for name, c := range map[string]struct {
		id   flowauth.Identity
		want int
	}{
		"nobody":     {flowauth.Identity{}, http.StatusUnauthorized},
		"agent":      {with(func(id *flowauth.Identity) { id.Agent = true }), http.StatusForbidden},
		"external":   {with(func(id *flowauth.Identity) { id.External = true }), http.StatusForbidden},
		"restricted": {with(func(id *flowauth.Identity) { id.RestrictedScope = flowauth.RestrictedScopeRefs }), http.StatusForbidden},
		"api key":    {leadIdentity, http.StatusForbidden},
		"mtls":       {with(func(id *flowauth.Identity) { id.AuthMethod = "mtls" }), http.StatusForbidden},
		"unmarked":   {with(func(id *flowauth.Identity) { id.Subject = "agt-1" }), http.StatusForbidden},
		"disabled":   {with(func(id *flowauth.Identity) { id.Subject = "sub-gone" }), http.StatusForbidden},
	} {
		for _, route := range [][2]string{
			{"GET", "/v1/push/sender-info"}, {"GET", "/v1/me/push-registrations"}, {"POST", "/v1/me/push-registrations"},
			{"DELETE", "/v1/me/push-registrations/x"}, {"GET", "/v1/me/notifications"},
		} {
			if status, body := e.call(c.id, route[0], route[1], relayBody("x", "t")); status != c.want {
				t.Errorf("%s %v: %d %s", name, route, status, body)
			}
		}
	}
	// Someone the directory doesn't list couldn't be woken.
	if status, _ := e.call(with(func(id *flowauth.Identity) { id.Subject = "sub-x" }), "POST", "/v1/me/push-registrations", relayBody("x", "t")); status != http.StatusForbidden {
		t.Errorf("unknown person: %d", status)
	}
}

// Nobody is connected. One wake stands for every pending approval.
func TestPushCoalescesApprovals(t *testing.T) {
	e := newPushEnv(t)
	e.register(annPerson, "ann-1")
	e.register(bobPerson, "bob-1") // may approve nothing
	since := e.pull(annPerson, "").GetNextCursor()
	e.dispatch()
	for _, id := range []string{"wi_s1", "wi_s2", "wi_s3"} {
		e.gateItem(id)
	}
	if r := e.wake(); r.ID != "ann-1" {
		t.Fatalf("woke %s", r.ID)
	}
	e.noWake()
	page := e.pull(annPerson, fmt.Sprintf("since=%d", since))
	if got := shown(page); !slices.Equal(got, []string{"wi_s1", "wi_s2", "wi_s3"}) || page.GetHasMore() || page.GetResyncRequired() {
		t.Fatalf("pull = %v", page)
	}
	if got := shown(e.pull(bobPerson, "")); len(got) != 0 {
		t.Fatalf("bob sees %v", got)
	}

	// Offboarded people aren't woken, and are again when they are back.
	e.dir.enable("sub-ann", false)
	e.gateItem("wi_s4")
	e.noWake()
	e.dir.enable("sub-ann", true)
	e.wake()

	// Losing the role ends the wakes, once a sign-in says so.
	demoted := annPerson
	demoted.Groups = nil
	e.pull(demoted, "")
	e.gateItem("wi_s5")
	e.noWake()
}

func TestPullPagesAndSharesTheStreamCursor(t *testing.T) {
	e := newPushEnv(t)
	start := e.pull(annPerson, "since=0").GetNextCursor()
	ws := e.dial("ann", "since="+strconv.FormatInt(start, 10))
	ws.next() // the badge
	for i := range 5 {
		e.gateItem(fmt.Sprintf("wi_p%d", i))
	}
	var streamed []string
	for len(streamed) < 5 {
		if f := ws.next(); f["id"] != nil {
			streamed = append(streamed, f["id"].(string))
		}
	}
	var pulled []string
	cursor := start
	for pages := 1; ; pages++ {
		p := e.pull(annPerson, fmt.Sprintf("since=%d&limit=2", cursor))
		for _, n := range p.GetNotifications() {
			pulled = append(pulled, n.GetId())
		}
		if p.GetNextCursor() <= cursor || len(p.GetNotifications()) > 2 {
			t.Fatalf("page %d from %d: %v", pages, cursor, p)
		}
		cursor = p.GetNextCursor()
		if !p.GetHasMore() {
			break
		}
	}
	if !slices.Equal(pulled, streamed) {
		t.Fatalf("pulled %v, streamed %v", pulled, streamed)
	}
	// Nothing is new after what the stream delivered, and asking again is safe.
	if p := e.pull(annPerson, "since="+streamed[4]); len(p.GetNotifications()) != 0 || strconv.FormatInt(p.GetNextCursor(), 10) != streamed[4] {
		t.Fatalf("after the stream: %v", p)
	}

	// A cursor that Flow never gave out starts over.
	p := e.pull(annPerson, "since=99999")
	if !p.GetResyncRequired() || p.GetNextCursor() != cursor || !slices.Contains(shown(p), "wi_p0") {
		t.Fatalf("resync = %v", p)
	}
	for _, bad := range []string{"since=-1", "since=x", "limit=0", "limit=x", "surface=desktop"} {
		if status, _ := e.call(annPerson, http.MethodGet, "/v1/me/notifications?"+bad, ""); status != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, status)
		}
	}
}

func TestPullReconciles(t *testing.T) {
	e := newPushEnv(t)
	for _, id := range []string{"wi_a", "wi_b", "wi_c"} {
		e.gateItem(id)
	}
	e.item("wi_mine", "ins_ha", "stp_ha_open", "ann")
	e.gateItem("wi_open")
	first := e.pull(annPerson, "")
	if got := shown(first); !slices.Equal(got, []string{"wi_a", "wi_b", "wi_c", "wi_mine", "wi_open"}) {
		t.Fatalf("first pull %v", got)
	}
	since := first.GetNextCursor()
	move := func(id, step string) {
		t.Helper()
		if _, err := e.ns.PatchWorkItem(context.Background(), id, &domain.WorkItemPatch{CurrentStepID: &step}); err != nil {
			t.Fatal(err)
		}
	}
	e.approve("wi_a", "ann")     // decided by the caller
	e.approve("wi_open", "bob")  // by someone else: still pending
	move("wi_b", "stp_rev_done") // resolved
	move("wi_c", "stp_rev_work") // rejected
	other := "bob"               // reassigned
	if _, err := e.ns.PatchWorkItem(context.Background(), "wi_mine", &domain.WorkItemPatch{AssignedAgentID: &other}); err != nil {
		t.Fatal(err)
	}
	p := e.pull(annPerson, fmt.Sprintf("since=%d", since))
	got := dismissed(p)
	if len(p.GetNotifications()) != 0 || len(got) != 4 || p.GetNextCursor() <= since || p.GetDismissalsTruncated() {
		t.Fatalf("second pull %v", p)
	}
	for _, n := range first.GetNotifications() {
		id, _ := strconv.ParseInt(n.GetId(), 10, 64)
		if n.GetChannel() != "wi_open" && got[n.GetChannel()] < id {
			t.Errorf("%s is dismissed up to %d, not %d", n.GetChannel(), got[n.GetChannel()], id)
		}
	}
	// From the start only what is pending is there.
	if got := shown(e.pull(annPerson, "since=0")); !slices.Equal(got, []string{"wi_open"}) {
		t.Fatalf("fresh pull %v", got)
	}

	// The item is resolved behind the stream's back: no dismiss was stored, and
	// the device's cursor is past the notification.
	done := "stp_rev_done"
	if _, err := e.store.PatchWorkItem(context.Background(), "wi_open", &domain.WorkItemPatch{CurrentStepID: &done}); err != nil {
		t.Fatal(err)
	}
	p = e.pull(annPerson, fmt.Sprintf("since=%d", p.GetNextCursor()))
	if _, ok := dismissed(p)["wi_open"]; !ok || len(p.GetNotifications()) != 0 {
		t.Fatalf("silently resolved: %v", p)
	}
}

// A cutoff never takes down a request that is still pending in the same item.
func TestPullCutoffSparesPending(t *testing.T) {
	e := newPushEnv(t)
	e.gateItem("wi_x")
	approval := e.pull(annPerson, "").GetNotifications()[0].GetId()
	for _, who := range []string{"ann", "bob"} { // assigned to ann, then away
		if _, err := e.ns.PatchWorkItem(context.Background(), "wi_x", &domain.WorkItemPatch{AssignedAgentID: &who}); err != nil {
			t.Fatal(err)
		}
	}
	p := e.pull(annPerson, "since=0")
	id, _ := strconv.ParseInt(approval, 10, 64)
	if got := shown(p); !slices.Equal(got, []string{"wi_x"}) || dismissed(p)["wi_x"] >= id {
		t.Fatalf("pull = %v", p)
	}
	p = e.pull(annPerson, "since="+approval)
	if up := dismissed(p)["wi_x"]; up >= id {
		t.Fatalf("dismissed up to %d, which hides the pending %d", up, id)
	}
}
