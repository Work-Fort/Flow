// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// newReleaseEnv is newGateEnv for stored builds, with a promote_release hook on
// the gate's pass transition, the channel at revision 4 and wi_1 at the gate.
func newReleaseEnv(t *testing.T, open func(t *testing.T) domain.Store, approvers int) *gateEnv {
	t.Helper()
	e := newGateEnv(t, open, storedSubject(), approvers)
	tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
	e.must(err)
	tmpl.IntegrationHooks = append(tmpl.IntegrationHooks, domain.IntegrationHook{ID: "hk_p", TemplateID: "tpl_g", TransitionID: "trn_pass",
		Event: "on_transition", AdapterType: "combine", Action: domain.HookActionPromoteRelease, Config: json.RawMessage(`{}`)})
	e.must(domain.ValidateReleaseHooks(tmpl))
	e.must(e.store.UpdateTemplate(e.ctx, tmpl))
	e.bundles.revision = 4
	e.bundles.store("prj_1", "app_1", shaA, "job-a", digestD)
	e.bundles.store("prj_1", "app_1", shaB, "job-b", digestE)
	e.item("wi_1", `{"project":"prj_1","app":"app_1","channel":"live","old_source":"`+shaA+`","old_digest":"`+digestD+`"}`)
	e.must(e.move("wi_1", "stored"))
	return e
}

func (e *gateEnv) hookError(id string) string {
	e.Helper()
	w, err := e.store.GetWorkItem(e.ctx, id)
	e.must(err)
	var f struct {
		Err string `json:"last_hook_error"`
	}
	e.must(json.Unmarshal(w.Fields, &f))
	return f.Err
}

// sent checks that Combine got exactly n promotion requests, each with want.
func (e *gateEnv) sent(n int, want *combinev1.WebBundleReleaseTarget) {
	e.Helper()
	e.bundles.mu.Lock()
	defer e.bundles.mu.Unlock()
	if len(e.bundles.promoted) != n {
		e.Fatalf("%d promotion requests, want %d: %v", len(e.bundles.promoted), n, e.bundles.promoted)
	}
	for _, body := range e.bundles.promoted {
		var req combinev1.PromoteWebBundleRequest
		e.must(wire.Unmarshal([]byte(body), &req))
		if !proto.Equal(req.GetTarget(), want) {
			e.Fatalf("sent %s, want %v", body, want)
		}
	}
}

// audited checks that the audit events of typ name the approvers and the whole
// saved target, and returns how many there are.
func (e *gateEnv) audited(typ domain.AuditEventType, g *domain.GateSubject, approvers ...string) int {
	e.Helper()
	events, err := e.store.ListAuditEventsByWorkflow(e.ctx, "ins_g")
	e.must(err)
	n := 0
	for _, ev := range events {
		if ev.Type != typ {
			continue
		}
		n++
		var p struct {
			Item       string              `json:"work_item_id"`
			Subject    *domain.GateSubject `json:"subject"`
			ApprovedBy []struct {
				Approver, Kind, Principal string
			} `json:"approved_by"`
		}
		e.must(json.Unmarshal(ev.Payload, &p))
		if p.Item != "wi_1" || p.Subject == nil || p.Subject.ID != g.ID || p.Subject.ComputeDigest() != g.Digest || ev.AgentID == "" {
			e.Fatalf("%s = %s by %q", typ, ev.Payload, ev.AgentID)
		}
		var got []string
		for _, a := range p.ApprovedBy {
			if a.Kind != "user" || a.Principal != "sub-"+a.Approver {
				e.Fatalf("%s approver = %+v", typ, a)
			}
			got = append(got, a.Approver)
		}
		// A retry adds the approval that made it.
		if s := strings.Join(got, " "); !strings.HasPrefix(s, strings.Join(approvers, " ")) || s == "" {
			e.Fatalf("%s approved by %q, want %q", typ, s, approvers)
		}
	}
	return n
}

func releaseTarget(sha, digest string, prior int64) *combinev1.WebBundleReleaseTarget {
	return &combinev1.WebBundleReleaseTarget{ProjectId: "prj_1", AppId: "app_1", Channel: "live", SourceSha: sha, Digest: digest, ExpectedPriorRevision: &prior}
}

// RunReleases checks, against a store, that an approved release goes live in
// Combine exactly as it was saved at the gate, once.
func RunReleases(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("the saved target goes live, not the item's fields", func(t *testing.T) {
		e := newReleaseEnv(t, open, 2)
		g := e.gate("wi_1").Subject
		e.fields("wi_1", map[string]any{"project": "prj_2", "app": "app_2", "channel": "preview", "old_source": shaB, "old_digest": digestE})
		_, err := e.approve("wi_1", "ann", g.Digest)
		e.must(err)
		e.at("wi_1", "gate")
		e.sent(0, nil)
		_, err = e.approve("wi_1", "bob", g.Digest)
		e.must(err)
		e.at("wi_1", "done")
		e.sent(1, releaseTarget(shaA, digestD, 4))
		if n := e.audited(domain.AuditEventReleasePromoted, g, "ann", "bob"); n != 1 {
			t.Fatalf("%d releases audited", n)
		}
	})

	t.Run("a first release and a rollback use the same hook", func(t *testing.T) {
		e := newReleaseEnv(t, open, 1)
		_, err := e.svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_1", CallerID: "bob"})
		e.must(err)
		e.sent(0, nil)
		e.bundles.set(func() { e.bundles.revision = 0 })
		for i, build := range [][2]string{{shaA, digestD}, {shaB, digestE}, {shaA, digestD}} {
			id := fmt.Sprintf("wi_r%d", i)
			e.item(id, `{"project":"prj_1","app":"app_1","channel":"live","old_source":"`+build[0]+`","old_digest":"`+build[1]+`"}`)
			e.must(e.move(id, "stored"))
			_, err := e.approve(id, "ann", e.gate(id).Subject.Digest)
			e.must(err)
			e.at(id, "done")
			e.bundles.set(func() {
				if !proto.Equal(e.bundles.live, releaseTarget(build[0], build[1], int64(i))) || e.bundles.revision != i+1 {
					t.Fatalf("live = %v at %d", e.bundles.live, e.bundles.revision)
				}
			})
		}
	})

	t.Run("a lost answer is retried safely after a restart", func(t *testing.T) {
		e := newReleaseEnv(t, open, 1)
		g := e.gate("wi_1").Subject
		e.bundles.promote = func(w http.ResponseWriter) {
			e.bundles.answerPromote(httptest.NewRecorder(), []byte(e.bundles.promoted[0])) // goes live
			panic(http.ErrAbortHandler)                                                    // the answer is lost
		}
		if _, err := e.approve("wi_1", "ann", g.Digest); !errors.Is(err, domain.ErrHookFailed) || !workflow.IsRecordedButBlocked(err) {
			t.Fatalf("approve = %v", err)
		}
		e.at("wi_1", "gate")
		if !strings.Contains(e.hookError("wi_1"), "may be live") || e.audited(domain.AuditEventForgeHookFailed, g, "ann") != 1 {
			t.Fatalf("last_hook_error = %q", e.hookError("wi_1"))
		}
		e.bundles.set(func() { e.bundles.promote = nil })
		e.restart()
		_, err := e.approve("wi_1", "ann", g.Digest)
		e.must(err)
		e.at("wi_1", "done")
		e.sent(2, releaseTarget(shaA, digestD, 4))
		if e.bundles.revision != 5 || e.hookError("wi_1") != "" || e.audited(domain.AuditEventReleasePromoted, g, "ann") != 1 {
			t.Fatalf("revision %d, last_hook_error %q", e.bundles.revision, e.hookError("wi_1"))
		}
	})

	t.Run("a caller that hangs up does not stop the release", func(t *testing.T) {
		e := newReleaseEnv(t, open, 1)
		g := e.gate("wi_1").Subject
		ctx, cancel := context.WithCancel(e.ctx)
		e.bundles.promote = func(w http.ResponseWriter) {
			cancel()
			e.bundles.answerPromote(w, []byte(e.bundles.promoted[0]))
		}
		_, err := e.svc.ApproveItem(ctx, workflow.ApproveRequest{WorkItemID: "wi_1", CallerID: "ann", SubjectDigest: g.Digest,
			Approver: workflow.Approver{Kind: workflow.ApproverUser, Principal: "sub-ann"}})
		e.must(err)
		e.at("wi_1", "done")
		if e.audited(domain.AuditEventReleasePromoted, g, "ann") != 1 {
			t.Fatal("not audited")
		}
	})

	t.Run("a stale approval goes back to the gate", func(t *testing.T) {
		e := newReleaseEnv(t, open, 2)
		old := e.gate("wi_1").Subject
		e.bundles.set(func() { e.bundles.revision = 7 })
		_, err := e.approve("wi_1", "ann", old.Digest)
		e.must(err)
		if _, err := e.approve("wi_1", "bob", old.Digest); !errors.Is(err, domain.ErrReleaseStale) {
			t.Fatalf("approve = %v", err)
		}
		e.at("wi_1", "gate")
		e.sent(1, releaseTarget(shaA, digestD, 4)) // not retried
		now := e.gate("wi_1").Subject
		if now.ID == old.ID || now.Digest == old.Digest || now.Action["expected_prior_revision"] != "7" {
			t.Fatalf("subject = %+v", now)
		}
		if !strings.Contains(e.hookError("wi_1"), "needs a new approval") || e.audited(domain.AuditEventForgeHookFailed, old, "ann", "bob") != 1 {
			t.Fatalf("last_hook_error = %q", e.hookError("wi_1"))
		}
		if _, err := e.approve("wi_1", "ann", old.Digest); !errors.Is(err, domain.ErrGateSubjectMismatch) {
			t.Fatalf("old digest: %v", err)
		}
		// Earlier approvals do not count: it takes two again.
		_, err = e.approve("wi_1", "ann", now.Digest)
		e.must(err)
		e.at("wi_1", "gate")
		_, err = e.approve("wi_1", "bob", now.Digest)
		e.must(err)
		e.at("wi_1", "done")
		if e.bundles.revision != 8 || e.hookError("wi_1") != "" || e.audited(domain.AuditEventReleasePromoted, now, "ann", "bob") != 1 {
			t.Fatalf("revision %d, last_hook_error %q", e.bundles.revision, e.hookError("wi_1"))
		}
	})

	t.Run("a stale approval whose new target cannot be saved", func(t *testing.T) {
		e := newReleaseEnv(t, open, 1)
		old := e.gate("wi_1").Subject
		e.bundles.set(func() { e.bundles.revision, e.bundles.promotion = 7, answerCode(http.StatusBadGateway, "down") })
		if _, err := e.approve("wi_1", "ann", old.Digest); !errors.Is(err, domain.ErrReleaseStale) || !strings.Contains(err.Error(), "could not save") {
			t.Fatalf("approve = %v", err)
		}
		e.at("wi_1", "gate")
		e.bundles.set(func() { e.bundles.promotion = nil })
		if _, err := e.approve("wi_1", "ann", old.Digest); !errors.Is(err, domain.ErrReleaseStale) {
			t.Fatalf("approve again = %v", err)
		}
		if now := e.gate("wi_1").Subject; now.Action["expected_prior_revision"] != "7" || e.bundles.revision != 7 {
			t.Fatalf("subject = %+v at %d", now, e.bundles.revision)
		}
	})

	t.Run("any other failure leaves the item at the gate", func(t *testing.T) {
		for name, tc := range map[string]struct {
			answer func(http.ResponseWriter)
			want   error
			why    string
		}{
			"no access":      {answerCode(http.StatusForbidden, "forbidden"), domain.ErrPermissionDenied, "forbidden"},
			"no receipt":     {answerCode(http.StatusUnprocessableEntity, "no_receipt"), domain.ErrInvalidState, "no_receipt"},
			"other conflict": {answerCode(http.StatusConflict, "locked"), domain.ErrInvalidState, "locked"},
			"Combine is down": {answerCode(http.StatusServiceUnavailable, "down"), domain.ErrRuntimeUnavailable,
				"503"},
			"another promotion": {func(w http.ResponseWriter) {
				_, _ = w.Write([]byte(`{"promotion":{"project_id":"prj_1","app_id":"app_1","channel":"live","digest":"` + digestE + `","source_sha":"` + shaA + `","revision":"5"}}`))
			}, domain.ErrInvalidState, "does not name the approved target"},
		} {
			t.Run(name, func(t *testing.T) {
				e := newReleaseEnv(t, open, 1)
				g := e.gate("wi_1").Subject
				e.bundles.promote = tc.answer
				_, err := e.approve("wi_1", "ann", g.Digest)
				if !errors.Is(err, domain.ErrHookFailed) || !errors.Is(err, tc.want) || errors.Is(err, domain.ErrReleaseStale) {
					t.Fatalf("approve = %v", err)
				}
				e.at("wi_1", "gate")
				if now := e.gate("wi_1").Subject; now.ID != g.ID {
					t.Fatalf("subject = %+v", now)
				}
				if !strings.Contains(e.hookError("wi_1"), tc.why) || e.audited(domain.AuditEventForgeHookFailed, g, "ann") != 1 || e.audited(domain.AuditEventReleasePromoted, g) != 0 {
					t.Fatalf("last_hook_error = %q", e.hookError("wi_1"))
				}
			})
		}
	})

	t.Run("nothing goes live without Combine", func(t *testing.T) {
		e := newReleaseEnv(t, open, 1)
		g := e.gate("wi_1").Subject
		e.svc = workflow.New(e.store, nil, evaluators.New())
		if _, err := e.approve("wi_1", "ann", g.Digest); !errors.Is(err, domain.ErrRuntimeUnavailable) {
			t.Fatalf("approve = %v", err)
		}
		e.at("wi_1", "gate")
	})

	t.Run("the hook goes only on an approval of a subject", func(t *testing.T) {
		e := newReleaseEnv(t, open, 1)
		for name, change := range map[string]func(*domain.WorkflowTemplate){
			"another adapter":        func(w *domain.WorkflowTemplate) { w.IntegrationHooks[1].AdapterType = "github" },
			"not out of a gate":      func(w *domain.WorkflowTemplate) { w.IntegrationHooks[1].TransitionID = "trn_ready" },
			"the rejection":          func(w *domain.WorkflowTemplate) { w.IntegrationHooks[1].TransitionID = "trn_back" },
			"a missing transition":   func(w *domain.WorkflowTemplate) { w.IntegrationHooks[1].TransitionID = "trn_x" },
			"a gate without subject": func(w *domain.WorkflowTemplate) { w.Steps[2].Approval.Subject = nil },
		} {
			tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
			e.must(err)
			if len(tmpl.IntegrationHooks) != 2 || tmpl.IntegrationHooks[1].Action != domain.HookActionPromoteRelease {
				t.Fatalf("hooks = %+v", tmpl.IntegrationHooks)
			}
			change(tmpl)
			if err := domain.ValidateReleaseHooks(tmpl); !errors.Is(err, domain.ErrValidation) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}
