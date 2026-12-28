// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/provisioncaller"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// setupEnv serves the routes for project setups, and the notification stream,
// over a real engine that calls a stand-in for Hive over HTTP.
type setupEnv struct {
	*flowPartFixture
	engine *provisioning.Engine
	srv    *httptest.Server

	mu    sync.Mutex
	paths []string
	auths []string
}

// newSetupEnv has a Hive that answers the routes for provisioning, or an older
// one without them.
func newSetupEnv(t *testing.T, older bool) *setupEnv {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	e := &setupEnv{flowPartFixture: newFlowPartFixture(t, store)}
	hive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.paths, e.auths = append(e.paths, r.Method+" "+r.URL.Path), append(e.auths, r.Header.Get("Authorization"))
		e.mu.Unlock()
		var answer proto.Message
		switch {
		case older:
		case r.URL.Path == "/v1/provisioning/preview":
			answer = &hivev1.PreviewProjectProvisioningResponse{Audience: &commonv1.EffectiveAudience{Scope: commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM, Digest: "aud-1", HumanCount: 3}}
		case r.URL.Path == "/v1/provisioning/projects":
			answer = &hivev1.ProvisionProjectResponse{Project: &hivev1.ProjectRecord{Id: "h-1", Name: "orbit"}, Revision: 1}
		}
		if answer == nil {
			http.NotFound(w, r)
			return
		}
		body, err := wire.Marshal(answer)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(hive.Close)

	hub := notifications.WrapStore(store).Hub()
	e.engine = newProvisioningEngine(ServerConfig{Store: store, Provisioning: provisioncaller.New(map[string]svcclient.Config{
		provisioning.ServiceHive: {BaseURL: hive.URL, Token: "flow-token"},
	})}, e.authz, e.part, hub)
	mux := http.NewServeMux()
	registerProvisioningRoutes(mux, e.engine)
	registerNotificationRoutes(mux, store, workflow.New(store, nil, evaluators.New()), e.authz, hub, e.engine.MayRead, mayReadCeremony(e.authz))
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := flowauth.Identity{Issuer: testIssuer, Subject: r.Header.Get("X-Test-User"), AuthMethod: r.Header.Get("X-Test-Auth")}
		if id.AuthMethod == "" {
			id.AuthMethod = "oidc"
		}
		mux.ServeHTTP(w, r.WithContext(flowauth.ContextWithIdentity(r.Context(), id)))
	}))
	t.Cleanup(e.srv.Close)
	t.Cleanup(hub.Close)
	return e
}

func (e *setupEnv) as(user, auth, method, path string, req, resp proto.Message) int {
	e.t.Helper()
	var body io.Reader
	if req != nil {
		data, err := wire.Marshal(req)
		if err != nil {
			e.t.Fatal(err)
		}
		body = strings.NewReader(string(data))
	}
	r, err := http.NewRequestWithContext(e.t.Context(), method, e.srv.URL+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	r.Header.Set("X-Test-User", user)
	r.Header.Set("X-Test-Auth", auth)
	r.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	if res.StatusCode < 300 && resp != nil {
		if err := wire.Unmarshal(data, resp); err != nil {
			e.t.Fatalf("%s %s: %v: %s", method, path, err, data)
		}
	} else if res.StatusCode >= 300 {
		e.t.Logf("%s %s as %s: %d %s", method, path, user, res.StatusCode, data)
	}
	return res.StatusCode
}

// stream reads the progress frames that user gets.
func (e *setupEnv) stream(user string) <-chan *flowv1.ProjectProvisioningProgressEvent {
	e.t.Helper()
	conn, resp, err := websocket.Dial(e.t.Context(), "ws"+strings.TrimPrefix(e.srv.URL, "http")+NotificationPath,
		&websocket.DialOptions{HTTPHeader: http.Header{"X-Test-User": {user}}})
	if err != nil {
		e.t.Fatal(err)
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	e.t.Cleanup(func() { _ = conn.CloseNow() })
	out := make(chan *flowv1.ProjectProvisioningProgressEvent, 64)
	ready := make(chan struct{})
	go func() {
		defer close(out)
		first := true
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			if first {
				first = false
				close(ready)
			}
			var ev flowv1.ProjectProvisioningProgressEvent
			if strings.Contains(string(data), `"project_provisioning"`) && wire.Unmarshal(data, &ev) == nil {
				out <- &ev
			}
		}
	}()
	select { // the first badge shows that the stream listens
	case <-ready:
	case <-time.After(5 * time.Second):
		e.t.Fatal("the stream sent nothing")
	}
	return out
}

const setupRuns = "/v1/project-provisionings"

var setupChoices = &flowv1.PlanProjectRequest{Choices: &flowv1.ProjectChoices{TeamId: "team-a", DisplayName: "Orbit", Slug: "orbit"}}

// Vectors stream-gap-refresh and stream-authorization-lost, on Flow's side, and
// the runs of start-double-click over HTTP.
func TestProjectSetupOverHTTP(t *testing.T) {
	e := newSetupEnv(t, false)
	const me = "person-1"
	var plan flowv1.PlanProjectResponse
	if got := e.as(me, "", http.MethodPost, "/v1/project-plans", setupChoices, &plan); got != http.StatusCreated {
		t.Fatalf("plan: %d", got)
	}
	// Only people who are signed in directly, and only the one of the plan.
	if got := e.as("service-all", "mtls", http.MethodPost, "/v1/project-plans", setupChoices, nil); got != http.StatusForbidden {
		t.Errorf("a service's plan: %d", got)
	}
	start := &flowv1.StartProjectProvisioningRequest{PlanId: plan.GetPlanId(), ClientRequestId: "click-1"}
	if got := e.as("person-2", "", http.MethodPost, setupRuns, start, nil); got < 400 {
		t.Errorf("another person started the plan: %d", got)
	}

	mine, other := e.stream(me), e.stream("person-9")
	var started, again flowv1.StartProjectProvisioningResponse
	if got := e.as(me, "", http.MethodPost, setupRuns, start, &started); got != http.StatusCreated {
		t.Fatalf("start: %d", got)
	}
	if got := e.as(me, "", http.MethodPost, setupRuns, start, &again); got != http.StatusOK || again.GetRun().GetRunId() != started.GetRun().GetRunId() {
		t.Errorf("replay: %d %v", got, &again)
	}
	id := started.GetRun().GetRunId()
	for range 10 {
		if err := e.engine.Advance(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	var got flowv1.GetProjectProvisioningResponse
	if code := e.as(me, "", http.MethodGet, setupRuns+"/"+id, nil, &got); code != http.StatusOK || got.GetRun().GetState() != commonv1RunSucceeded {
		t.Fatalf("get: %d %v", code, got.GetRun())
	}
	if code := e.as("person-9", "", http.MethodGet, setupRuns+"/"+id, nil, nil); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Errorf("another person read the run: %d", code)
	}
	var list flowv1.ListProjectProvisioningsResponse
	if code := e.as(me, "", http.MethodGet, setupRuns+"?page_size=5", nil, &list); code != http.StatusOK || len(list.GetRuns()) != 1 {
		t.Errorf("list: %d %v", code, &list)
	}
	if code := e.as(me, "", http.MethodGet, setupRuns+"?page_size=many", nil, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("a bad page_size: %d", code)
	}

	// The versions have no gap, and the last one is that of the run.
	last := int64(0)
	for last < got.GetRun().GetEventVersion() {
		select {
		case ev := <-mine:
			if ev.GetRunId() != id || last != 0 && ev.GetEventVersion() != last+1 {
				t.Fatalf("event %v after version %d", ev, last)
			}
			last = ev.GetEventVersion()
		case <-time.After(5 * time.Second):
			t.Fatalf("no event after version %d of %d", last, got.GetRun().GetEventVersion())
		}
	}

	// A person who left the team gets nothing more, on the open stream too.
	e.dir.mu.Lock()
	e.dir.teams[0].Members = e.dir.teams[0].Members[1:]
	e.dir.mu.Unlock()
	if code := e.as(me, "", http.MethodGet, setupRuns+"/"+id, nil, nil); code < 400 {
		t.Errorf("read after leaving the team: %d", code)
	}
	run, err := e.store.GetProvisioningRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if e.engine.MayRead(t.Context(), provisioning.Person{Issuer: testIssuer, Subject: me}, run) {
		t.Error("the stream still sends to a person who left the team")
	}
	select {
	case ev := <-other:
		t.Errorf("another person got %v", ev)
	default:
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if slices.ContainsFunc(e.auths, func(a string) bool { return a != "Bearer flow-token" }) {
		t.Errorf("a call was not made as Flow: %v", e.auths)
	}
}

const commonv1RunSucceeded = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_SUCCEEDED

// Vector older-service-fails-closed.
func TestProjectPlanWithAnOlderHive(t *testing.T) {
	e := newSetupEnv(t, true)
	var plan flowv1.PlanProjectResponse
	if got := e.as("person-1", "", http.MethodPost, "/v1/project-plans", setupChoices, &plan); got != http.StatusCreated {
		t.Fatalf("plan: %d", got)
	}
	if !slices.ContainsFunc(plan.GetComponents(), func(c *flowv1.ComponentPlan) bool {
		return c.GetService() == provisioning.ServiceHive && c.GetAvailability() == flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_UNSUPPORTED
	}) {
		t.Errorf("components = %v", plan.GetComponents())
	}
	if got := e.as("person-1", "", http.MethodPost, setupRuns, &flowv1.StartProjectProvisioningRequest{PlanId: plan.GetPlanId(), ClientRequestId: "c"}, nil); got < 400 {
		t.Errorf("the plan was started: %d", got)
	}
	for _, p := range e.paths {
		if !strings.HasPrefix(p, "POST /v1/provisioning/") {
			t.Errorf("fell back to %s", p)
		}
	}
}
