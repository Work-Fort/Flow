// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/ceremony"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	cerIssuer = "https://id.example.com"
	cerPerson = "248289761001"
	cerSource = "sha256:0470f17376c00f347b06040ec2ccbc0622d59a07bf2a8fd5ad5d4059cf0400df"
	cerKey    = "sha256:0585a15c3cf22425084434159372bccd6e0805f63945ba7f6dabcbfe174f91e9"
	cerGate   = "sha256:3b067a2ace73129a6c9243b31fba0e1182fe4dc38192e1ad3c70309623d93930"
	cerStart  = "2026-12-27T09:00:00Z"
)

// ceremonyEnv serves /v1/ceremonies as the "given" of the contract vectors says.
type ceremonyEnv struct {
	t     *testing.T
	store domain.Store
	svc   *workflow.Service
	cer   *ceremony.Service
	mux   *http.ServeMux

	mu      sync.Mutex
	origins []*pylonv1.CeremonyOrigin
	down    bool
	now     time.Time
	nextID  string
	frames  []*flowv1.CeremonyRequest
	reg     *domain.CeremonyRegistry
	authz   *AuthzService
}

func (e *ceremonyEnv) CeremonyOrigins(context.Context) ([]*pylonv1.CeremonyOrigin, error) {
	if e.down {
		return nil, errors.New("pylon is down")
	}
	return e.origins, nil
}

func origin(id string, rev int64) *pylonv1.CeremonyOrigin {
	return &pylonv1.CeremonyOrigin{Id: id, Origin: "https://" + id + ".fort.example", RpId: id + ".fort.example", Revision: rev}
}

func newCeremonyEnv(t *testing.T, approvers int) *ceremonyEnv {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now, _ := time.Parse(time.RFC3339, cerStart)
	e := &ceremonyEnv{t: t, store: store, mux: http.NewServeMux(), now: now, nextID: "cer_1", origins: []*pylonv1.CeremonyOrigin{origin("keys", 7)}}
	e.reg = &domain.CeremonyRegistry{
		Recipients: []domain.CeremonyRecipient{{TargetNodeID: "node-1", RecipientID: "rcp-1", KeyFingerprint: cerKey, DeliveryServiceID: "service-delivery"}},
		Actions: []domain.CeremonyAction{{Action: "install-credentials", TargetNodeID: "node-1", RecipientID: "rcp-1", OriginIDs: []string{"keys"},
			Operators: []domain.CeremonyPerson{{Issuer: cerIssuer, Subject: cerPerson}}}},
	}
	e.register()
	ctx := t.Context()
	params := map[string]string{"action": "install-credentials", "target_node_id": "node-1", "recipient_id": "rcp-1", "source_revision_digest": "{{field.source}}",
		"ceremony_origin_id": "keys", "delivery_service_id": "service-delivery", "operator_issuer": cerIssuer, "operator_subject": cerPerson}
	for _, err := range []error{
		store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_c", Name: "c", Version: 1,
			Steps: []domain.Step{
				{ID: "stp_todo", TemplateID: "tpl_c", Key: "todo", Name: "Todo", Type: domain.StepTypeTask},
				{ID: "stp_unlock", TemplateID: "tpl_c", Key: "unlock", Name: "Unlock", Type: domain.StepTypeGate, Position: 1,
					Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: approvers,
						Subject: &domain.GateSubjectConfig{Kind: domain.GateKindCeremony, Params: params}}},
				{ID: "stp_done", TemplateID: "tpl_c", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
			},
			Transitions: []domain.Transition{
				{ID: "trn_in", TemplateID: "tpl_c", Key: "in", Name: "In", FromStepID: "stp_todo", ToStepID: "stp_unlock"},
				{ID: "trn_out", TemplateID: "tpl_c", Key: "out", Name: "Out", FromStepID: "stp_unlock", ToStepID: "stp_done"},
			}}),
		store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_c", TemplateID: "tpl_c", TemplateVersion: 1, TeamID: "t", Name: "c"}),
		store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_1", InstanceID: "ins_c", Title: "x", CurrentStepID: "stp_todo", Priority: domain.PriorityNormal,
			Fields: json.RawMessage(`{"source":"` + cerSource + `"}`)}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	e.svc = workflow.New(store, nil, evaluators.New()).WithGateSubjectResolver(domain.GateKindCeremony, ceremony.GateResolver{})
	dir := fixedDirectory{list: []domain.Principal{{Kind: "user", Principal: cerPerson, Enabled: true}, {Kind: "user", Principal: "248289761002", Enabled: true},
		{Kind: "user", Principal: "248289761003", Enabled: true}, {Kind: "agent", Principal: "agt-1", Enabled: true}}}
	e.cer = ceremony.New(ceremony.Config{Store: store, Origins: e, Principals: dir, Issuer: cerIssuer, FortID: "fort-1", Advance: e.svc.AdvanceCeremonyGate,
		Now: func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }, NewID: func() string { return e.nextID },
		Publish: func(r *domain.CeremonyRequest) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.frames = append(e.frames, wiremap.CeremonyToProto(r))
		}})
	e.authz = NewAuthzService(store, mustPolicy(t, `{"flow": [
		{"project": "*", "principals": ["248289761001", "248289761002", "248289761003"], "capabilities": ["ceremony:request", "work_item:read"]},
		{"project": "*", "principals": ["248289761002"], "capabilities": ["ceremony:link"]},
		{"project": "*", "principals": ["service-delivery", "service-other"], "capabilities": ["ceremony:deliver"]},
		{"project": "*", "principals": ["service-all"], "capabilities": ["*"]}]}`), "service-admin").WithMainIssuer(cerIssuer)
	registerCeremonyRoutes(e.mux, e.authz, e.cer)
	api := humago.New(e.mux, huma.DefaultConfig("test", "1"))
	registerWorkItemSearchRoutes(api, clockStore{store, e}, e.svc, e.authz)
	return e
}

// clockStore counts ceremonies by the clock of the vectors.
type clockStore struct {
	domain.Store
	e *ceremonyEnv
}

func (s clockStore) CountCeremoniesFor(ctx context.Context, issuer, subject string, _ time.Time) (int, error) {
	return s.Store.CountCeremoniesFor(ctx, issuer, subject, s.e.now)
}

func (e *ceremonyEnv) register() {
	e.t.Helper()
	if err := e.store.SetCeremonyRegistry(e.t.Context(), e.reg, &domain.AuditEvent{Type: domain.AuditEventCeremonyRegistry}); err != nil {
		e.t.Fatal(err)
	}
}

// enterGate puts wi_1 at its gate with the revision that the vectors use.
func (e *ceremonyEnv) enterGate(revision, source string) {
	e.t.Helper()
	g := &domain.GateSubject{ID: "gsub_" + revision[len(revision)-4:], WorkItemID: "wi_1", StepID: "stp_unlock", Kind: domain.GateKindCeremony, Ref: source,
		Action: map[string]string{"action": "install-credentials", "target_node_id": "node-1", "recipient_id": "rcp-1", "source_revision_digest": source,
			"ceremony_origin_id": "keys", "delivery_service_id": "service-delivery", "operator_issuer": cerIssuer, "operator_subject": cerPerson, "gate_revision": revision}}
	g.Digest = g.ComputeDigest()
	todo, gate := "stp_todo", "stp_unlock"
	if _, err := e.store.PatchWorkItem(e.t.Context(), "wi_1", &domain.WorkItemPatch{CurrentStepID: &todo}); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.store.PatchWorkItem(e.t.Context(), "wi_1", &domain.WorkItemPatch{CurrentStepID: &gate, GateSubject: g}); err != nil {
		e.t.Fatal(err)
	}
}

func cerIdentity(caller string) flowauth.Identity {
	if n, ok := strings.CutPrefix(caller, "person-"); ok {
		return flowauth.Identity{Issuer: cerIssuer, Subject: "24828976100" + n, Username: caller, AuthMethod: "oidc"}
	}
	return flowauth.Identity{Subject: caller, AuthMethod: "mtls"}
}

func (e *ceremonyEnv) call(id flowauth.Identity, route, body string) (int, string) {
	method, path, _ := strings.Cut(route, " ")
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, r.WithContext(flowauth.ContextWithIdentity(r.Context(), id)))
	return rr.Code, rr.Body.String()
}

func (e *ceremonyEnv) step() string {
	w, err := e.store.GetWorkItem(e.t.Context(), "wi_1")
	if err != nil {
		e.t.Fatal(err)
	}
	return w.CurrentStepID
}

type cerVector struct {
	ID       string   `json:"id"`
	Services []string `json:"services"`
	Steps    []struct {
		Kind, Description, Caller, Route string
		Request                          json.RawMessage
		Expect                           struct {
			Status   int             `json:"http_status"`
			Type     string          `json:"response_type"`
			Response json.RawMessage `json:"response"`
		}
	} `json:"steps"`
}

func contractFile(t *testing.T, name string, v any) {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", name))
	if err == nil {
		err = json.Unmarshal(data, v)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// ceremonyEvents plays the events of the vectors that change something for Flow.
// The empty ones happen elsewhere. An event that isn't here fails the test.
var ceremonyEvents = map[string]func(e *ceremonyEnv){
	"person-1 confirms with their hardware key at the ceremony origin, and service-delivery verifies it.": nil,
	"The answer to the claim gets lost. service-delivery has no record that a dispatch started.":          nil,
	"The dispatch reaches rcp-1 twice.": nil,
	"A super admin moves the origin keys in Pylon to https://keys2.fort.example: revision 8.": func(e *ceremonyEnv) {
		e.origins = []*pylonv1.CeremonyOrigin{origin("keys2", 8)}
		e.origins[0].Id = "keys"
	},
	"Flow's clock and that of service-delivery pass 2026-12-27T09:10:00Z before the dispatch.": passDeadline,
	"A delivery of cer_1 for node-2 reaches rcp-1. It is the first one.":                       nil,
	"A delivery of cer_1 for rcp-2 reaches rcp-1.":                                             nil,
	"A delivery of cer_1 with the fingerprint of a key that rcp-1 has replaced reaches rcp-1.": nil,
	"The right delivery of cer_1 reaches rcp-1 for the first time after 2026-12-27T09:10:00Z.": passDeadline,
	"The origin keys is deleted, and Scope finds no entry with that ID.":                       func(e *ceremonyEnv) { e.origins = nil },
	"A super admin updates the origin keys in Pylon: revision 8.":                              func(e *ceremonyEnv) { e.origins = []*pylonv1.CeremonyOrigin{origin("keys", 8)} },
	"A super admin deletes the origin keys and registers it again with the same address.":      func(e *ceremonyEnv) { e.origins = []*pylonv1.CeremonyOrigin{origin("keys", 9)} },
	"rcp-1 is registered with another key.":                                                    func(e *ceremonyEnv) { e.reg.Recipients[0].KeyFingerprint = "sha256:other"; e.register() },
	"wi_1 leaves stp_unlock and enters it again with another subject.": func(e *ceremonyEnv) {
		e.enterGate("sha256:"+strings.Repeat("e", 64), "sha256:"+strings.Repeat("f", 64))
	},
	"An administrator changes the policy: the origin keys is no longer allowed for rcp-1. The registrations and the gate stay the same.": func(e *ceremonyEnv) {
		e.reg.Actions[0].OriginIDs = []string{"elsewhere"}
		e.register()
	},
	"Flow can't reach Pylon.":                             func(e *ceremonyEnv) { e.down = true },
	"Flow's clock passes expires_at.":                     passDeadline,
	"The connection to rcp-1 breaks during the dispatch.": nil,
	"The approvers approve wi_1 at the gate.": func(e *ceremonyEnv) {
		g, err := e.store.LatestGateSubject(e.t.Context(), "wi_1", "stp_unlock")
		if err == nil {
			_, err = e.svc.ApproveItem(e.t.Context(), workflow.ApproveRequest{WorkItemID: "wi_1", AgentID: "approver", SubjectDigest: g.Digest})
		}
		if err != nil {
			e.t.Fatal(err)
		}
		if e.step() != "stp_unlock" {
			e.t.Error("an approval alone opened the gate")
		}
	},
	"The browser returns to Scope by a deep link that names cer_1.":                            nil,
	"Android stops Scope while the browser is open. Scope kept only the transaction_id cer_1.": nil,
}

func passDeadline(e *ceremonyEnv) { e.now, _ = time.Parse(time.RFC3339, "2026-12-27T09:10:00Z") }

// TestCeremonyVectors replays every vector of Proto's
// contract-tests/ceremonies.json against the routes, and compares whole answers.
func TestCeremonyVectors(t *testing.T) {
	var doc struct{ Vectors []cerVector }
	contractFile(t, "ceremonies.json", &doc)
	if len(doc.Vectors) < 44 {
		t.Fatalf("only %d vectors", len(doc.Vectors))
	}
	for _, v := range doc.Vectors {
		t.Run(v.ID, func(t *testing.T) {
			e := newCeremonyEnv(t, 1)
			e.enterGate(cerGate, cerSource)
			both := domain.CeremonyRecipient{TargetNodeID: "node-1", RecipientID: "rcp-2", KeyFingerprint: "sha256:two", DeliveryServiceID: "service-delivery"}
			switch v.ID { // what its "given" adds
			case "ceremony-gate-other-action":
				one := e.reg.Actions[0]
				rotate, two := one, one
				rotate.Action, two.RecipientID = "rotate-credentials", "rcp-2"
				e.reg.Recipients, e.reg.Actions = append(e.reg.Recipients, both), append(e.reg.Actions, rotate, two)
				e.register()
			case "ceremony-direct-not-allowed":
				e.reg.Recipients = append(e.reg.Recipients, both)
				e.register()
			case "ceremony-origin-not-allowed":
				e.origins = append(e.origins, origin("more", 5))
			}
			calls := 0
			for i, s := range v.Steps {
				if s.Kind == "event" {
					play, ok := ceremonyEvents[s.Description]
					if !ok {
						t.Fatalf("step %d: unknown event %q", i, s.Description)
					}
					if play != nil {
						play(e)
					}
					continue
				}
				if s.Kind != "call" || !strings.Contains(s.Route, "/v1/") {
					continue // to Pylon, or a frame to Scope
				}
				calls++
				var want struct {
					Binding struct {
						ID string `json:"request_id"`
					} `json:"binding"`
					Updated time.Time `json:"updated_at"`
				}
				if err := json.Unmarshal(s.Expect.Response, &want); err != nil {
					t.Fatal(err)
				}
				if want.Binding.ID != "" {
					e.nextID = want.Binding.ID
				}
				// A refusal has no time, but the state it left behind has: see the next read.
				for _, later := range v.Steps[i+1:] {
					if !want.Updated.IsZero() || later.Kind == "event" || !strings.HasPrefix(s.Route, "POST ") {
						break
					}
					if strings.HasPrefix(later.Route, "GET /v1/ceremonies/") {
						_ = json.Unmarshal(later.Expect.Response, &struct {
							Updated *time.Time `json:"updated_at"`
						}{&want.Updated})
					}
				}
				if want.Updated.After(e.now) {
					e.now = want.Updated
				}
				status, body := e.call(cerIdentity(s.Caller), s.Route, string(s.Request))
				if status != s.Expect.Status {
					t.Fatalf("step %d: %s %s: %d %s, want %d %s", i, s.Caller, s.Route, status, body, s.Expect.Status, s.Expect.Response)
				}
				got, exp := decodeNamed(t, s.Expect.Type, []byte(body)), decodeNamed(t, s.Expect.Type, s.Expect.Response)
				if !proto.Equal(got, exp) {
					t.Errorf("step %d: %s %s:\n got %v\nwant %v", i, s.Caller, s.Route, got, exp)
				}
			}
			if calls == 0 {
				t.Error("nothing was called")
			}
			for _, f := range e.frames {
				if f.GetBinding().GetRequestId() == "" {
					t.Error("a frame without a request")
				}
			}
		})
	}
}

// decodeNamed decodes a message strictly. A requester's id is Flow's own: the
// examples make one up.
func decodeNamed(t *testing.T, name string, raw []byte) proto.Message {
	t.Helper()
	mt, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(name))
	if err != nil {
		t.Fatal(err)
	}
	m := mt.New().Interface()
	if err := protojson.Unmarshal(raw, m); err != nil {
		t.Fatalf("%s: %v in %s", name, err, raw)
	}
	switch r := m.(type) {
	case *flowv1.CeremonyRequest:
		r.GetRequester().Id = ""
	case *flowv1.ListCeremoniesResponse:
		for _, c := range r.GetCeremonies() {
			c.GetRequester().Id = ""
		}
	}
	return m
}

func TestCeremonySubjectDigests(t *testing.T) {
	var doc struct {
		Digests []struct {
			ID, Canonical, Digest string
			Binding               json.RawMessage
		} `json:"subject_digests"`
	}
	contractFile(t, "ceremonies.json", &doc)
	if len(doc.Digests) < 3 {
		t.Fatalf("only %d examples", len(doc.Digests))
	}
	for _, d := range doc.Digests {
		b := &flowv1.CeremonyBinding{}
		if err := protojson.Unmarshal(d.Binding, b); err != nil {
			t.Fatal(err)
		}
		bound := wiremap.CeremonyBindingFromProto(b)
		if got := string(domain.CeremonyCanonical(&bound)); got != d.Canonical {
			t.Errorf("%s: canonical %q, want %q", d.ID, got, d.Canonical)
		}
		if got := domain.CeremonyDigest(&bound); got != d.Digest {
			t.Errorf("%s: digest %s, want %s", d.ID, got, d.Digest)
		}
	}
	if n := (&flowv1.CeremonyBinding{}).ProtoReflect().Descriptor().Fields().Len(); n != 16 {
		t.Errorf("CeremonyBinding has %d fields: the digest v1 covers 16", n)
	}
}

func (e *ceremonyEnv) mustCall(caller, route string, req proto.Message, status int) *flowv1.CeremonyRequest {
	e.t.Helper()
	body, err := wire.Marshal(req)
	if err != nil {
		e.t.Fatal(err)
	}
	got, answer := e.call(cerIdentity(caller), route, string(body))
	if got != status {
		e.t.Fatalf("%s %s: %d %s, want %d", caller, route, got, answer, status)
	}
	out := &flowv1.CeremonyRequest{}
	if status < 300 {
		if err := wire.Unmarshal([]byte(answer), out); err != nil {
			e.t.Fatal(err)
		}
	}
	return out
}

func createRequest(gate string) *flowv1.CreateCeremonyRequest {
	q := &flowv1.CreateCeremonyRequest{CeremonyOriginId: "keys", TargetNodeId: "node-1", RecipientId: "rcp-1", Action: "install-credentials",
		SourceRevisionDigest: cerSource, OperatorIssuer: cerIssuer, OperatorSubject: cerPerson}
	if gate != "" {
		q.LinkedWorkItemId, q.LinkedGateStepId, q.LinkedGateRevision = "wi_1", "stp_unlock", gate
	}
	return q
}

func claimRequest(r *flowv1.CeremonyRequest, id string) *flowv1.ClaimCeremonyRequest {
	return &flowv1.ClaimCeremonyRequest{RequestId: r.GetBinding().GetRequestId(), ClaimId: id, SubjectDigest: r.GetSubjectDigest(), OperatorIssuer: cerIssuer,
		OperatorSubject: cerPerson, CeremonyOriginId: "keys", CeremonyRegistrationRevision: 7, Origin: "https://keys.fort.example", RpId: "keys.fort.example"}
}

func readyReceipt(r *flowv1.CeremonyRequest, claim, key string) *flowv1.RecordCeremonyReceiptRequest {
	return &flowv1.RecordCeremonyReceiptRequest{RequestId: r.GetBinding().GetRequestId(), IdempotencyKey: key, ClaimId: claim, SubjectDigest: r.GetSubjectDigest(),
		Outcome: flowv1.CeremonyState_CEREMONY_STATE_READY, RecipientId: "rcp-1", InstalledRevision: cerSource}
}

// TestCeremonyOpensTheGate goes through a real gate: neither an approval nor the
// ceremony alone opens it, in either order.
func TestCeremonyOpensTheGate(t *testing.T) {
	enter := func(t *testing.T, e *ceremonyEnv) *domain.GateSubject {
		t.Helper()
		if _, err := e.svc.TransitionItem(t.Context(), workflow.TransitionRequest{WorkItemID: "wi_1", TransitionID: "trn_in", ActorAgentID: "a"}); err != nil {
			t.Fatal(err)
		}
		g, err := e.store.LatestGateSubject(t.Context(), "wi_1", "stp_unlock")
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	deliver := func(e *ceremonyEnv, g *domain.GateSubject) {
		r := e.mustCall("person-2", "POST /v1/ceremonies", createRequest(g.Action[domain.CeremonyGateRevision]), 201)
		e.mustCall("service-delivery", "POST /v1/ceremonies/cer_1/claim", claimRequest(r, "clm-1"), 200)
		e.mustCall("service-delivery", "POST /v1/ceremonies/cer_1/receipt", readyReceipt(r, "clm-1", "k1"), 200)
	}
	approve := func(t *testing.T, e *ceremonyEnv, g *domain.GateSubject) {
		t.Helper()
		if _, err := e.svc.ApproveItem(t.Context(), workflow.ApproveRequest{WorkItemID: "wi_1", AgentID: "approver", SubjectDigest: g.Digest}); err != nil {
			t.Fatal(err)
		}
	}
	at := func(t *testing.T, e *ceremonyEnv, want string) {
		t.Helper()
		if got := e.step(); got != want {
			t.Fatalf("the item is at %s, want %s", got, want)
		}
	}
	t.Run("approval first", func(t *testing.T) {
		e := newCeremonyEnv(t, 1)
		g := enter(t, e)
		approve(t, e, g)
		at(t, e, "stp_unlock")
		deliver(e, g)
		at(t, e, "stp_done")
		h, err := e.store.GetTransitionHistory(t.Context(), "wi_1")
		if err != nil || len(h) != 2 || h[1].TriggeredBy != "approver" {
			t.Errorf("history %v, %v", h, err)
		}
	})
	t.Run("ceremony first", func(t *testing.T) {
		e := newCeremonyEnv(t, 1)
		g := enter(t, e)
		deliver(e, g)
		at(t, e, "stp_unlock")
		approve(t, e, g)
		at(t, e, "stp_done")
	})
	t.Run("no approval needed", func(t *testing.T) {
		e := newCeremonyEnv(t, 0)
		deliver(e, enter(t, e))
		at(t, e, "stp_done")
	})
	t.Run("the sweep moves an item that was left behind", func(t *testing.T) {
		e := newCeremonyEnv(t, 0)
		g := enter(t, e)
		advance := e.cer
		e.cer = nil
		*advance = *ceremony.New(ceremony.Config{Store: e.store, Origins: e, Principals: fixedDirectory{list: []domain.Principal{{Kind: "user", Principal: cerPerson, Enabled: true}}},
			Issuer: cerIssuer, FortID: "fort-1", Now: func() time.Time { return e.now }, NewID: func() string { return "cer_1" }})
		deliver(e, g)
		at(t, e, "stp_unlock")
		again := ceremony.New(ceremony.Config{Store: e.store, Advance: e.svc.AdvanceCeremonyGate})
		if err := again.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		at(t, e, "stp_done")
		if left, err := e.store.ListCeremonyGates(t.Context()); err != nil || len(left) != 0 {
			t.Errorf("%d gates left, %v", len(left), err)
		}
	})
	t.Run("a new visit needs a new ceremony", func(t *testing.T) {
		e := newCeremonyEnv(t, 1)
		deliver(e, enter(t, e))
		e.enterGate("sha256:"+strings.Repeat("e", 64), cerSource)
		g, err := e.store.LatestGateSubject(t.Context(), "wi_1", "stp_unlock")
		if err != nil {
			t.Fatal(err)
		}
		approve(t, e, g)
		at(t, e, "stp_unlock")
	})
}

// TestCeremonyRace lets claims and cancels race: exactly one wins.
func TestCeremonyRace(t *testing.T) {
	for range 5 {
		e := newCeremonyEnv(t, 1)
		r := e.mustCall("person-2", "POST /v1/ceremonies", createRequest(""), 201)
		var wg sync.WaitGroup
		won := make(chan string, 8)
		for i := range 8 {
			wg.Go(func() {
				caller, route, req := "service-delivery", "claim", proto.Message(claimRequest(r, "clm-"+string(rune('a'+i))))
				if i%2 == 0 {
					caller, route, req = "person-1", "cancel", &flowv1.CancelCeremonyRequest{RequestId: "cer_1"}
				}
				body, _ := wire.Marshal(req)
				status, answer := e.call(cerIdentity(caller), "POST /v1/ceremonies/cer_1/"+route, string(body))
				if status == 200 {
					won <- route
				} else if status != 409 || !strings.Contains(answer, "CLAIM_CONFLICT") {
					t.Errorf("%s: %d %s", route, status, answer)
				}
			})
		}
		wg.Wait()
		if len(won) != 1 {
			t.Fatalf("%d calls won", len(won))
		}
	}
}

// TestCeremonyRights checks who may claim, and that nothing but a named right
// allows it.
func TestCeremonyRights(t *testing.T) {
	e := newCeremonyEnv(t, 1)
	r := e.mustCall("person-2", "POST /v1/ceremonies", createRequest(""), 201)
	body, _ := wire.Marshal(claimRequest(r, "clm-1"))
	delivery := cerIdentity("service-delivery")
	person, agentKey, external := delivery, delivery, delivery
	person.AuthMethod, person.Issuer = "oidc", cerIssuer
	agentKey.AuthMethod, agentKey.AgentKey = "key", true
	external.External = true
	for name, id := range map[string]flowauth.Identity{
		"everything":     cerIdentity("service-all"),
		"a bootstrap":    cerIdentity("service-admin"),
		"another":        cerIdentity("service-other"),
		"a person":       person,
		"an agent key":   agentKey,
		"another fort's": external,
		"by username":    {Subject: "x", Username: "service-delivery", AuthMethod: "mtls"},
	} {
		if status, answer := e.call(id, "POST /v1/ceremonies/cer_1/claim", string(body)); status != 403 || !strings.Contains(answer, "UNAUTHORIZED_SERVICE") {
			t.Errorf("%s: %d %s", name, status, answer)
		}
	}
	// The same for a service bound to a recipient, but that the policy gives "*" only.
	e.reg.Recipients[0].DeliveryServiceID = "service-all"
	e.register()
	e.nextID = "cer_2"
	r = e.mustCall("person-2", "POST /v1/ceremonies", createRequest(""), 201)
	e.mustCall("service-all", "POST /v1/ceremonies/cer_2/claim", claimRequest(r, "clm-1"), 403)

	if status, _ := e.call(flowauth.Identity{}, "GET /v1/ceremonies", ""); status != 401 {
		t.Errorf("nobody: %d", status)
	}
	if status, _ := e.call(cerIdentity("person-3"), "POST /v1/ceremonies/cer_1/cancel", `{"request_id":"cer_1"}`); status != 404 {
		t.Errorf("cancel by a stranger: %d", status)
	}
	if status, _ := e.call(delivery, "POST /v1/ceremonies/cer_1/cancel", `{"request_id":"cer_1"}`); status != 403 {
		t.Errorf("cancel by the service: %d", status)
	}
	if status, _ := e.call(cerIdentity("service-other"), "POST /v1/ceremonies", `{}`); status != 403 {
		t.Errorf("create without the right: %d", status)
	}

	// Without a policy nobody may do anything.
	mux := http.NewServeMux()
	registerCeremonyRoutes(mux, NewAuthzService(e.store, nil, "service-delivery"), e.cer)
	e.mux = mux
	e.mustCall("service-delivery", "POST /v1/ceremonies/cer_1/claim", claimRequest(r, "clm-1"), 403)
	e.mustCall("person-2", "POST /v1/ceremonies", createRequest(""), 403)
}

// TestCeremonyKeepsNoCallerText checks that a refused body leaves no trace, and
// that a receipt's key is stored and shown nowhere.
func TestCeremonyKeepsNoCallerText(t *testing.T) {
	e := newCeremonyEnv(t, 1)
	r := e.mustCall("person-2", "POST /v1/ceremonies", createRequest(""), 201)
	for _, body := range []string{`{"request_id":"cer_1","error_message":"hunter2"}`, `{"hunter2":1}`, `hunter2`, `{"claim_id":"hun ter2"}`} {
		for _, call := range []string{"claim", "receipt"} {
			if status, answer := e.call(cerIdentity("service-delivery"), "POST /v1/ceremonies/cer_1/"+call, body); status != 400 || answer != `{"title":"Bad Request","status":400}` {
				t.Errorf("%s %s: %d %s", call, body, status, answer)
			}
		}
	}
	e.mustCall("service-delivery", "POST /v1/ceremonies/cer_1/claim", claimRequest(r, "clm-1"), 200)
	e.mustCall("service-delivery", "POST /v1/ceremonies/cer_1/receipt", readyReceipt(r, "clm-1", "my-own-key"), 200)
	rec, err := e.store.GetCeremony(t.Context(), "cer_1")
	if err != nil || strings.Contains(wiremap.CeremonyToProto(rec.Request).String()+rec.ReceiptKey+rec.ReceiptBody, "my-own-key") {
		t.Errorf("stored %v, %v", rec, err)
	}
	var types []string
	for _, actor := range []string{"248289761002", "service-delivery"} {
		events, err := e.store.ListAuditEventsByAgent(t.Context(), actor)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			types = append(types, string(ev.Type))
			if strings.Contains(string(ev.Payload), "my-own-key") || strings.Contains(string(ev.Payload), "clm-1") {
				t.Errorf("the audit trail has caller text: %s", ev.Payload)
			}
		}
	}
	slices.Sort(types)
	if got := strings.Join(types, " "); got != "ceremony_claimed ceremony_created ceremony_ready" {
		t.Errorf("audited %s", got)
	}

	// The key is taken for this service, whatever the request.
	e.nextID = "cer_2"
	r2 := e.mustCall("person-2", "POST /v1/ceremonies", createRequest(""), 201)
	e.mustCall("service-delivery", "POST /v1/ceremonies/cer_2/claim", claimRequest(r2, "clm-2"), 200)
	raw, _ := wire.Marshal(readyReceipt(r2, "clm-2", "my-own-key"))
	if status, answer := e.call(cerIdentity("service-delivery"), "POST /v1/ceremonies/cer_2/receipt", string(raw)); status != 409 || !strings.Contains(answer, "REPLAY_REJECTED") {
		t.Errorf("a key used twice: %d %s", status, answer)
	}
}

func TestCeremonyPagesAndLimits(t *testing.T) {
	e := newCeremonyEnv(t, 1)
	for _, id := range []string{"cer_a", "cer_b", "cer_c"} {
		e.nextID = id
		q := createRequest("")
		e.mustCall("person-2", "POST /v1/ceremonies", q, 201)
	}
	var got []string
	token := ""
	for range 4 {
		status, body := e.call(cerIdentity("person-1"), "GET /v1/ceremonies?page_size=2&page_token="+token, "")
		var page flowv1.ListCeremoniesResponse
		if err := wire.Unmarshal([]byte(body), &page); status != 200 || err != nil {
			t.Fatalf("%d %s", status, body)
		}
		for _, c := range page.Ceremonies {
			got = append(got, c.GetBinding().GetRequestId())
		}
		if token = page.NextPageToken; token == "" {
			break
		}
	}
	if strings.Join(got, " ") != "cer_c cer_b cer_a" {
		t.Errorf("pages have %v", got)
	}
	for _, q := range []string{"state=PENDING", "state=nope", "state=unspecified", "page_size=0", "page_token=%21"} {
		status, body := e.call(cerIdentity("person-1"), "GET /v1/ceremonies?"+q, "")
		var p commonv1.Problem
		if err := protojson.Unmarshal([]byte(body), &p); status != 400 || err != nil {
			t.Errorf("%s: %d %s", q, status, body)
		}
	}
	long := createRequest("")
	e.nextID = "cer_long"
	raw, _ := wire.Marshal(long)
	status, body := e.call(cerIdentity("person-2"), "POST /v1/ceremonies", strings.Replace(string(raw), "{", `{"ttl":"86400s",`, 1))
	r := &flowv1.CeremonyRequest{}
	if err := wire.Unmarshal([]byte(body), r); status != 201 || err != nil || r.GetBinding().GetExpiresAt().AsTime().Sub(e.now) != ceremony.MaxTTL {
		t.Errorf("a day: %d %s", status, body)
	}
}
