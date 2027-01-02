// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// The bytes of statement and signature are neither text nor JSON.
const signatureJSON = `{"key_id":"key-1","algorithm":"alg/any","statement":"AP8KIg==","signature":"/gAB"}`

func (e *actionEnv) requireSignature(tplID string) {
	e.t.Helper()
	tmpl, err := e.store.GetTemplate(e.t.Context(), tplID)
	if err != nil {
		e.t.Fatal(err)
	}
	for i := range tmpl.Steps {
		if a := tmpl.Steps[i].Approval; a != nil {
			a.RequireSignature = true
		}
	}
	if err := e.store.UpdateTemplate(e.t.Context(), tmpl); err != nil {
		e.t.Fatal(err)
	}
}

func TestSignedDecisions(t *testing.T) {
	for _, verb := range []string{"approve", "reject"} {
		t.Run(verb, func(t *testing.T) {
			e := newActionEnv(t, nil)
			e.requireSignature("tpl_rev")
			noRole := annIdentity
			noRole.Groups = nil
			for id, want := range map[*flowauth.Identity]string{
				&annIdentity: `{"can_approve":true,"can_reject":true,"require_signature":true}`,
				&noRole:      `{"require_signature":true}`,
			} {
				if status, body := e.do(id, http.MethodGet, "/v1/items/wi_rev/gate", ""); status != http.StatusOK || string(body) != want {
					t.Errorf("gate = %d %s, want %s", status, body, want)
				}
			}
			for body, want := range map[string]int{
				`{}`:                 http.StatusUnprocessableEntity,
				`{"signature":null}`: http.StatusUnprocessableEntity,
				`{"signature":{}}`:   http.StatusBadRequest,
				`{"signature":{"key_id":"k","algorithm":"a","statement":"AA=="}}`:                  http.StatusBadRequest,
				`{"signature":{"key_id":"k","algorithm":"a","statement":"%%","signature":"AA=="}}`: http.StatusBadRequest,
			} {
				if status, got := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_rev/"+verb, body); status != want {
					t.Errorf("%s: %d %s, want %d", body, status, got, want)
				}
			}
			if status, body := e.do(&annIdentity, http.MethodGet, "/v1/items/wi_rev/approvals", ""); status != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
				t.Fatalf("approvals after refusals = %d %s", status, body)
			}
			if status, body := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_rev/"+verb, `{"comment":"ok","signature":`+signatureJSON+`}`); status != http.StatusOK {
				t.Fatalf("signed %s: %d %s", verb, status, body)
			}
			_, body := e.do(&annIdentity, http.MethodGet, "/v1/items/wi_rev/approvals", "")
			var list []json.RawMessage
			if err := json.Unmarshal(body, &list); err != nil || len(list) != 1 {
				t.Fatalf("approvals = %s, %v", body, err)
			}
			var a flowv1.WorkItemApproval
			if err := wire.Unmarshal(list[0], &a); err != nil {
				t.Fatal(err)
			}
			s := a.GetSignature()
			if s.GetKeyId() != "key-1" || s.GetAlgorithm() != "alg/any" || string(s.GetStatement()) != "\x00\xff\n\"" || string(s.GetSignature()) != "\xfe\x00\x01" ||
				a.GetDecision() != map[string]string{"approve": "approved", "reject": "rejected"}[verb] || a.GetWorkItemId() != "wi_rev" || a.GetComment() != "ok" || a.GetTimestamp() == nil {
				t.Errorf("approval = %s", list[0])
			}
		})
	}
	// Gates that do not ask for a signature say nothing about it, and
	// take one all the same.
	e := newActionEnv(t, nil)
	if _, body := e.do(&annIdentity, http.MethodGet, "/v1/items/wi_rev/gate", ""); strings.Contains(string(body), "require_signature") {
		t.Errorf("gate = %s", body)
	}
	if status, body := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_rev/approve", `{"signature":`+signatureJSON+`}`); status != http.StatusOK {
		t.Errorf("optional signature: %d %s", status, body)
	}
	if status, body := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_pub/approve", `{"commit":"`+strings.Repeat("a", 40)+`","signature":`+signatureJSON+`}`); status != http.StatusUnprocessableEntity {
		t.Errorf("signature with commit: %d %s", status, body)
	}
}

func TestInstanceEvents(t *testing.T) {
	ctx := context.Background()
	e := newActionEnv(t, nil)
	registerInstanceEventRoute(e.mux, e.store, e.svc, e.authz, 50*time.Millisecond)
	files, err := media.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := media.NewSigner([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	e.svc.WithMedia(workflow.MediaConfig{Store: files, Signer: signer, MaxUploadBytes: 1 << 10})
	docs := huma.DefaultConfig("media", "1")
	docs.OpenAPIPath, docs.DocsPath, docs.SchemasPath = "", "", "" // the mux has them
	registerMediaRoutes(humago.New(e.mux, docs), e.mux, e.svc, e.authz)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user := r.Header.Get("X-Test-User"); user != "" {
			r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Subject: "sub-" + user, Username: user, AuthMethod: "oidc"}))
		}
		e.mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(e.svc.ItemHints().Close) // before srv.Close, so streams end
	streams := &schedulesEnv{t: t, srv: srv}
	comment := func(s *sseStream, want string) {
		t.Helper()
		for {
			select {
			case c := <-s.comments:
				if c == want {
					return
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("no %q", want)
			}
		}
	}
	hint := func(s *sseStream, item, event string) {
		t.Helper()
		select {
		case ev := <-s.events:
			var m flowv1.InstanceItemEvent
			if err := wire.Unmarshal([]byte(ev.data), &m); err != nil || ev.event != event || m.GetEvent() != event || m.GetItemId() != item {
				t.Errorf("event = %+v (%v), want %s %s", ev, err, item, event)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s of %s", event, item)
		}
	}

	streams.stream("eve", "/v1/instances/ins_rev/events", "", http.StatusForbidden)
	streams.stream("", "/v1/instances/ins_rev/events", "", http.StatusForbidden)
	streams.stream("flow-lead", "/v1/instances/ins_rev_beta/events", "", http.StatusForbidden) // may read alpha only
	streams.stream("root", "/v1/instances/ins_none/events", "", http.StatusNotFound)

	alpha := streams.stream("flow-lead", "/v1/instances/ins_rev/events", "", http.StatusOK)
	beta := streams.stream("ann", "/v1/instances/ins_rev_beta/events", "", http.StatusOK) // reading is enough
	comment(alpha, "connected")
	comment(beta, "connected")
	comment(alpha, "keepalive")

	if status, body := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_rev/reject", `{}`); status != http.StatusOK {
		t.Fatalf("reject: %d %s", status, body)
	}
	hint(alpha, "wi_rev", domain.TriggerGateRejected)
	hint(alpha, "wi_rev", domain.TriggerItemEnteredStep)
	if _, err := e.svc.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_rev", TransitionID: "trn_rev_submit", ActorAgentID: "ann"}); err != nil {
		t.Fatal(err)
	}
	hint(alpha, "wi_rev", domain.TriggerItemEnteredStep)
	if status, body := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_rev/approve", `{}`); status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, body)
	}
	hint(alpha, "wi_rev", domain.TriggerGateApproved)
	hint(alpha, "wi_rev", domain.TriggerItemEnteredStep)
	beta.none(t)

	// The discussion and files, only to who follows the item's instance.
	att, err := e.svc.AddAttachment(ctx, workflow.AddAttachmentRequest{WorkItemID: "wi_rev", Filename: "a.txt", Body: strings.NewReader("hi"), Size: 2, CreatedBy: "ann"})
	if err != nil {
		t.Fatal(err)
	}
	hint(alpha, "wi_rev", workflow.HintAttachmentCreated)
	if status, body := e.do(&annIdentity, http.MethodDelete, "/v1/items/wi_rev/attachments/"+att.ID, ""); status != http.StatusNoContent {
		t.Fatalf("delete attachment: %d %s", status, body)
	}
	hint(alpha, "wi_rev", workflow.HintAttachmentDeleted)
	var made struct{ ID string }
	if status, body := e.do(&annIdentity, http.MethodPost, "/v1/items/wi_rev/comments", `{"body":"Hello"}`); status != http.StatusCreated {
		t.Fatalf("comment: %d %s", status, body)
	} else if err := json.Unmarshal(body, &made); err != nil {
		t.Fatal(err)
	}
	hint(alpha, "wi_rev", workflow.HintCommentCreated)
	if status, body := e.do(&annIdentity, http.MethodPatch, "/v1/items/wi_rev/comments/"+made.ID, `{"body":"Hello again"}`); status != http.StatusOK {
		t.Fatalf("edit: %d %s", status, body)
	}
	hint(alpha, "wi_rev", workflow.HintCommentUpdated)
	if status, body := e.do(&annIdentity, http.MethodDelete, "/v1/items/wi_rev/comments/"+made.ID, ""); status != http.StatusOK {
		t.Fatalf("delete: %d %s", status, body)
	}
	hint(alpha, "wi_rev", workflow.HintCommentDeleted)
	beta.none(t)
	if _, _, err := e.svc.CreateComment(ctx, workflow.CreateCommentRequest{WorkItemID: "wi_rev_beta", AuthorPrincipal: "ann", Body: "Beta"}); err != nil {
		t.Fatal(err)
	}
	hint(beta, "wi_rev_beta", workflow.HintCommentCreated)
	alpha.none(t)

	// The caller loses the instance: the open stream tells nothing more.
	inst, err := e.store.GetInstance(ctx, "ins_rev")
	if err != nil {
		t.Fatal(err)
	}
	inst.Move = &domain.InstanceMove{TeamID: inst.TeamID, ProjectID: "prj_beta", FromTeamID: inst.TeamID, FromProjectID: inst.ProjectID}
	if err := e.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	root := flowauth.Identity{Subject: "root", Username: "root", AuthMethod: "oidc", Groups: []string{"reviewers"}}
	if status, body := e.do(&root, http.MethodPost, "/v1/items/wi_rev_both/approve", `{}`); status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, body)
	}
	alpha.none(t)
}
