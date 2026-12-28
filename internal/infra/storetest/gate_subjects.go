// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/combine"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/workflow"
)

var (
	shaA    = strings.Repeat("a", 40)
	shaB    = strings.Repeat("b", 40)
	digestD = strings.Repeat("d", 64)
	digestE = strings.Repeat("e", 64)
)

// bundleServer is Combine's web bundle API, as far as Flow reads it.
type bundleServer struct {
	mu        sync.Mutex
	receipts  []map[string]any
	revision  int
	promotion func(w http.ResponseWriter) // overrides the promotion answer
	builds    func(w http.ResponseWriter) // overrides the builds answer
	pageSize  int
	// promoted are the promotion requests received, as sent. promote answers
	// one instead of the server; live is the last target that went live.
	promoted []string
	promote  func(w http.ResponseWriter)
	live     *combinev1.WebBundleReleaseTarget
}

// answerPromote does what Combine's POST /bundles/promotions does.
func (b *bundleServer) answerPromote(w http.ResponseWriter, body []byte) {
	var req combinev1.PromoteWebBundleRequest
	if err := wire.Unmarshal(body, &req); err != nil || req.GetTarget().ExpectedPriorRevision == nil {
		answerCode(http.StatusBadRequest, "invalid_request")(w)
		return
	}
	target := req.GetTarget()
	if !proto.Equal(target, b.live) {
		if target.GetExpectedPriorRevision() != int64(b.revision) {
			answerCode(http.StatusConflict, "stale_revision")(w)
			return
		}
		b.revision, b.live = b.revision+1, target
	}
	out, _ := wire.Marshal(&combinev1.PromoteWebBundleResponse{Promotion: &combinev1.WebBundlePromotion{ProjectId: target.GetProjectId(),
		AppId: target.GetAppId(), Channel: target.GetChannel(), Digest: target.GetDigest(), SourceSha: target.GetSourceSha(), Revision: int64(b.revision)}})
	_, _ = w.Write(out)
}

func (b *bundleServer) store(project, app, sha, job, digest string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.receipts = append(b.receipts, map[string]any{"project_id": project, "app_id": app,
		"source_sha": sha, "job_id": job, "digest": digest, "uploaded_at": "2026-12-22T12:00:00Z"})
}

func (b *bundleServer) set(fn func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fn()
}

func answerCode(status int, code string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": code})
	}
}

func (b *bundleServer) start(t *testing.T) *combine.Adapter {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/bundles/builds/{project}/{app}", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.builds != nil {
			b.builds(w)
			return
		}
		var all []map[string]any
		for _, rc := range b.receipts {
			if rc["project_id"] == r.PathValue("project") && rc["app_id"] == r.PathValue("app") {
				all = append(all, map[string]any{"receipt": rc})
			}
		}
		if len(all) == 0 {
			answerCode(http.StatusNotFound, "not_found")(w)
			return
		}
		from, size := 0, max(b.pageSize, 1)
		_, _ = fmt.Sscan(r.URL.Query().Get("page_token"), &from)
		out := map[string]any{}
		if from+size < len(all) {
			out["next_page_token"] = fmt.Sprint(from + size)
		}
		out["builds"] = all[min(from, len(all)):min(from+size, len(all))]
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("GET /api/v1/bundles/promotions/{project}/{app}/{channel}", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch {
		case b.promotion != nil:
			b.promotion(w)
		case b.revision == 0:
			answerCode(http.StatusNotFound, "not_promoted")(w)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"project_id": r.PathValue("project"), "app_id": r.PathValue("app"),
				"channel": r.PathValue("channel"), "revision": fmt.Sprint(b.revision), "digest": digestE, "source_sha": shaB})
		}
	})
	mux.HandleFunc("POST /api/v1/bundles/promotions", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.promoted = append(b.promoted, string(body))
		if b.promote != nil {
			b.promote(w)
			return
		}
		b.answerPromote(w, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a, err := combine.New(combine.Config{BaseURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// sinkNexus takes every job and answers reads from states.
type sinkNexus struct {
	mu     sync.Mutex
	states map[string]domain.NexusJobStatus
}

func (n *sinkNexus) SubmitJob(_ context.Context, spec json.RawMessage) (*domain.NexusJobStatus, error) {
	var doc struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, err
	}
	return &domain.NexusJobStatus{ID: doc.ID, State: "pending", Build: true}, nil
}

func (n *sinkNexus) GetJob(_ context.Context, id string) (*domain.NexusJobStatus, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if st, ok := n.states[id]; ok {
		return &st, nil
	}
	return &domain.NexusJobStatus{ID: id, State: "running", Build: true}, nil
}

func (*sinkNexus) JobRemoteDevices(context.Context, string) ([]domain.RemoteDeviceLease, error) {
	return nil, nil
}

func (n *sinkNexus) OpenArtifact(context.Context, string, string) (io.ReadCloser, error) {
	return nil, domain.ErrNotFound
}
func (*sinkNexus) StepLog(context.Context, string, string, int) (*domain.NexusStepLog, error) {
	return nil, domain.ErrNotFound
}
func (n *sinkNexus) ReplayWebhook(context.Context, string, string) (int, error) { return 0, nil }

type gateEnv struct {
	*testing.T
	ctx     context.Context
	store   domain.Store
	svc     *workflow.Service
	bundles *bundleServer
	combine *combine.Adapter
	nexus   *sinkNexus
	visits  int // subjects made by enter
}

const bundleFields = `{"project":"prj_1","app":"app_1","channel":"live"}`

// newGateEnv seeds build --ready--> gate --pass--> done, gate --back--> build,
// where build submits a job with an output sink when the item enters it from
// new, and the gate has subject.
func newGateEnv(t *testing.T, open func(t *testing.T) domain.Store, subject *domain.GateSubjectConfig, approvers int) *gateEnv {
	t.Helper()
	e := &gateEnv{T: t, ctx: context.Background(), store: open(t), bundles: &bundleServer{}, nexus: &sinkNexus{states: map[string]domain.NexusJobStatus{}}}
	hook := json.RawMessage(`{"job":{"owner":"agent:builder","build":{"profile":"web","repo":"app","ref":"{{field.source}}"},
		"output_sink":{"type":"{{field.sink}}","target":"{{field.target}}","output_names":["dist"]}}}`)
	step := func(id string, typ domain.StepType, pos int) domain.Step {
		return domain.Step{ID: "stp_" + id, TemplateID: "tpl_g", Key: id, Name: id, Type: typ, Position: pos}
	}
	gate := step("gate", domain.StepTypeGate, 2)
	gate.Approval = &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: approvers, RejectionStepID: "stp_new", Subject: subject}
	tr := func(id, from, to string) domain.Transition {
		return domain.Transition{ID: "trn_" + id, TemplateID: "tpl_g", Key: id, Name: id, FromStepID: "stp_" + from, ToStepID: "stp_" + to}
	}
	e.must(e.store.CreateTemplate(e.ctx, &domain.WorkflowTemplate{ID: "tpl_g", Name: "g", Version: 1,
		Steps: []domain.Step{step("new", domain.StepTypeTask, 0), step("build", domain.StepTypeTask, 1), gate, step("done", domain.StepTypeTask, 3)},
		Transitions: []domain.Transition{tr("build", "new", "build"), tr("again", "build", "new"), tr("ready", "build", "gate"),
			tr("stored", "new", "gate"), tr("pass", "gate", "done"), tr("back", "gate", "new")},
		IntegrationHooks: []domain.IntegrationHook{{ID: "hk_g", TemplateID: "tpl_g", TransitionID: "trn_build", Event: "transition", AdapterType: "nexus", Action: "submit_job", Config: hook}},
	}))
	e.must(e.store.CreateInstance(e.ctx, &domain.WorkflowInstance{ID: "ins_g", TemplateID: "tpl_g", TemplateVersion: 1, TeamID: "t", Name: "g", Status: domain.InstanceStatusActive}))
	e.combine = e.bundles.start(t)
	e.restart()
	return e
}

// restart replaces the service by a new one on the same store.
func (e *gateEnv) restart() {
	forges := domain.NewForgeRegistry()
	forges.Register(e.combine)
	e.svc = workflow.New(e.store, nil, evaluators.New()).WithNexus(e.nexus, "wh").WithForges(forges).WithGateSubjectResolver(domain.GateKindBundleRelease, e.combine)
}

func (e *gateEnv) must(err error) {
	e.Helper()
	if err != nil {
		e.Fatal(err)
	}
}

func (e *gateEnv) item(id, fields string) {
	e.Helper()
	e.must(e.store.CreateWorkItem(e.ctx, &domain.WorkItem{ID: id, InstanceID: "ins_g", Title: id, CurrentStepID: "stp_new", Priority: domain.PriorityNormal, Fields: json.RawMessage(fields)}))
}

func (e *gateEnv) fields(id string, set map[string]any) {
	e.Helper()
	patch := map[string]json.RawMessage{}
	for k, v := range set {
		patch[k], _ = json.Marshal(v)
	}
	_, err := e.store.PatchWorkItem(e.ctx, id, &domain.WorkItemPatch{FieldsPatch: patch})
	e.must(err)
}

func (e *gateEnv) move(id, tr string) error {
	_, err := e.svc.TransitionItem(e.ctx, workflow.TransitionRequest{WorkItemID: id, TransitionID: "trn_" + tr, ActorAgentID: "dev",
		Caller: workflow.Approver{Kind: workflow.ApproverUser, Principal: "sub-dev"}})
	return err
}

// finish delivers the end of a job as Nexus's webhooks do.
func (e *gateEnv) finish(job, commit string, r *domain.NexusSinkReceipt) {
	e.Helper()
	e.must(e.svc.HandleNexusEvent(e.ctx, workflow.NexusEvent{Type: workflow.NexusEventArtifactsReady,
		Data: workflow.NexusEventData{JobID: job, State: "collecting", Commit: commit}}))
	e.must(e.svc.HandleNexusEvent(e.ctx, workflow.NexusEvent{Type: workflow.NexusEventFinished,
		Data: workflow.NexusEventData{JobID: job, State: domain.NexusJobDone, SinkReceipt: r}}))
}

func webReceipt(app, sha, digest string) *domain.NexusSinkReceipt {
	return &domain.NexusSinkReceipt{Type: "web-bundle", Ref: "prj_1/" + app + "@" + sha, Digest: digest}
}

// built creates an item whose build of app at sha is done and stored.
func (e *gateEnv) built(id, app, sha, digest string) {
	e.Helper()
	e.item(id, fmt.Sprintf(`{"project":"prj_1","app":%q,"channel":"live","source":%q,"sink":"web-bundle","target":"prj_1/%s"}`, app, sha, app))
	e.must(e.move(id, "build"))
	job := "flow-" + id + "-1"
	e.bundles.store("prj_1", app, sha, job, digest)
	e.finish(job, sha, webReceipt(app, sha, digest))
}

func (e *gateEnv) gate(id string) workflow.GateDecisions {
	e.Helper()
	d, err := e.svc.GateDecisions(e.ctx, id, workflow.ApproveRequest{WorkItemID: id, CallerID: "ann"}, workflow.RejectRequest{WorkItemID: id, CallerID: "ann"})
	e.must(err)
	return d
}

func (e *gateEnv) approve(id, who, digest string) (*domain.WorkItem, error) {
	return e.svc.ApproveItem(e.ctx, workflow.ApproveRequest{WorkItemID: id, CallerID: who, SubjectDigest: digest,
		Approver: workflow.Approver{Kind: workflow.ApproverUser, Principal: "sub-" + who}})
}

func (e *gateEnv) at(id, step string) {
	e.Helper()
	w, err := e.store.GetWorkItem(e.ctx, id)
	e.must(err)
	if w.CurrentStepID != "stp_"+step {
		e.Fatalf("%s is at %s, want %s", id, w.CurrentStepID, step)
	}
}

// refused checks that the item cannot enter the gate, stays where it is and
// that the error is want and says why.
func (e *gateEnv) refused(id, tr, from string, want error, why string) {
	e.Helper()
	err := e.move(id, tr)
	if !errors.Is(err, want) || !strings.Contains(fmt.Sprint(err), why) {
		e.Fatalf("entering the gate: %v, want %v with %q", err, want, why)
	}
	e.at(id, from)
	if _, err := e.store.LatestGateSubject(e.ctx, id, "stp_gate"); !errors.Is(err, domain.ErrNotFound) {
		e.Fatalf("subject after a refusal: %v", err)
	}
}

func bundleSubject() *domain.GateSubjectConfig {
	return &domain.GateSubjectConfig{Kind: domain.GateKindBundleRelease, Params: map[string]string{
		"project_id": "{{field.project}}", "app_id": "{{field.app}}", "channel": "{{field.channel}}"}}
}

func storedSubject() *domain.GateSubjectConfig {
	c := bundleSubject()
	c.Params["source_sha"], c.Params["digest"] = "{{field.old_source}}", "{{field.old_digest}}"
	return c
}

// RunGateSubjects checks, against a store, that a gate's approvals are for the
// exact action saved when the item entered it.
func RunGateSubjects(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("a build is saved whole and approved by digest", func(t *testing.T) {
		e := newGateEnv(t, open, bundleSubject(), 1)
		e.bundles.revision = 4
		e.built("wi_1", "app_1", shaA, digestD)
		job, err := e.store.GetNexusJob(e.ctx, "flow-wi_1-1")
		e.must(err)
		if job.Commit != shaA || job.SinkReceipt == nil || *job.SinkReceipt != *webReceipt("app_1", shaA, digestD) {
			t.Fatalf("job record = %+v", job)
		}
		e.must(e.move("wi_1", "ready"))

		g := e.gate("wi_1").Subject
		if g == nil || g.Kind != "web-bundle-release" || g.Ref != shaA || g.Digest != g.ComputeDigest() || !reflect.DeepEqual(g.Action, map[string]string{
			"project_id": "prj_1", "app_id": "app_1", "channel": "live", "source_sha": shaA, "digest": digestD, "expected_prior_revision": "4"}) {
			t.Fatalf("subject = %+v", g)
		}
		var shown []string
		for _, d := range g.Details {
			shown = append(shown, d.Key+"="+d.Value)
		}
		if got := strings.Join(shown, " "); got != "destination=prj_1 / app_1 channel=live artifact_digest="+digestD+" expected_prior_revision=4" {
			t.Fatalf("details = %s", got)
		}

		// Later edits and a new live build change nothing.
		e.fields("wi_1", map[string]any{"app": "app_2", "channel": "preview", "nexus_sink_receipt": map[string]any{"digest": digestE}})
		e.bundles.set(func() { e.bundles.revision = 5 })
		if again := e.gate("wi_1").Subject; !reflect.DeepEqual(again, g) {
			t.Fatalf("subject changed: %+v", again)
		}

		for _, digest := range []string{"", digestE, digestD} {
			if _, err := e.approve("wi_1", "ann", digest); !errors.Is(err, domain.ErrGateSubjectMismatch) {
				t.Fatalf("approve with %q: %v", digest, err)
			}
		}
		if a, err := e.store.ListApprovals(e.ctx, "wi_1", ""); err != nil || len(a) != 0 {
			t.Fatalf("refused approvals were recorded: %v, %v", a, err)
		}
		_, err = e.approve("wi_1", "ann", g.Digest)
		e.must(err)
		e.at("wi_1", "done")
		a, err := e.store.ListApprovals(e.ctx, "wi_1", "stp_gate")
		e.must(err)
		if len(a) != 1 || a[0].SubjectID != g.ID || a[0].SubjectDigest != g.Digest || a[0].ApproverKind != "user" || a[0].ApproverPrincipal != "sub-ann" {
			t.Fatalf("approval = %+v", a[0])
		}
	})

	t.Run("the same bytes for another action need a new approval", func(t *testing.T) {
		for name, change := range map[string]func(e *gateEnv){
			"destination":    func(e *gateEnv) { e.fields("wi_1", map[string]any{"app": "app_2"}) },
			"channel":        func(e *gateEnv) { e.fields("wi_1", map[string]any{"channel": "preview"}) },
			"prior revision": func(e *gateEnv) { e.bundles.set(func() { e.bundles.revision = 8 }) },
			"nothing":        func(*gateEnv) {},
		} {
			t.Run(name, func(t *testing.T) {
				e := newGateEnv(t, open, storedSubject(), 2)
				for _, app := range []string{"app_1", "app_2"} {
					e.bundles.store("prj_1", app, shaA, "job-old-"+app, digestD)
				}
				e.item("wi_1", `{"project":"prj_1","app":"app_1","channel":"live","old_source":"`+shaA+`","old_digest":"`+digestD+`"}`)
				e.must(e.move("wi_1", "stored"))
				old := e.gate("wi_1").Subject
				if _, err := e.approve("wi_1", "ann", old.Digest); err != nil {
					t.Fatal(err)
				}
				e.at("wi_1", "gate") // one of two
				_, err := e.svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_1", CallerID: "bob"})
				e.must(err)
				change(e)
				e.must(e.move("wi_1", "stored"))
				now := e.gate("wi_1").Subject
				if now.ID == old.ID || (now.Digest == old.Digest) != (name == "nothing") {
					t.Fatalf("subject after coming back: %+v, was %+v", now, old)
				}
				if name != "nothing" {
					if _, err := e.approve("wi_1", "bob", old.Digest); !errors.Is(err, domain.ErrGateSubjectMismatch) {
						t.Fatalf("old digest: %v", err)
					}
				}
				// Ann's approval was for the earlier visit: Bob's is the first.
				_, err = e.approve("wi_1", "bob", now.Digest)
				e.must(err)
				e.at("wi_1", "gate")
				_, err = e.approve("wi_1", "ann", now.Digest)
				e.must(err)
				e.at("wi_1", "done")
			})
		}
	})

	t.Run("a move decided for an earlier visit is stale", func(t *testing.T) {
		e := newGateEnv(t, open, storedSubject(), 1)
		e.bundles.store("prj_1", "app_1", shaA, "job-old", digestD)
		e.item("wi_1", `{"project":"prj_1","app":"app_1","channel":"live","old_source":"`+shaA+`","old_digest":"`+digestD+`"}`)
		e.must(e.move("wi_1", "stored"))
		old := e.gate("wi_1").Subject
		_, err := e.svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_1", CallerID: "bob"})
		e.must(err)
		e.must(e.move("wi_1", "stored"))
		done, gate := "stp_done", "stp_gate"
		if _, err := e.store.PatchWorkItem(e.ctx, "wi_1", &domain.WorkItemPatch{CurrentStepID: &done, ExpectedStepID: &gate, ExpectedSubjectID: &old.ID}); !errors.Is(err, domain.ErrStaleWrite) {
			t.Fatalf("stale move: %v", err)
		}
		e.at("wi_1", "gate")
	})

	// Two apps built from one commit, each job reporting the other's receipt.
	swapped := func(t *testing.T, digest1, digest2 string) *gateEnv {
		e := newGateEnv(t, open, bundleSubject(), 1)
		for app, digest := range map[string]string{"app_1": digest1, "app_2": digest2} {
			id := "wi_" + app
			e.item(id, fmt.Sprintf(`{"project":"prj_1","app":%q,"channel":"live","source":%q,"sink":"web-bundle","target":"prj_1/%s"}`, app, shaA, app))
			e.must(e.move(id, "build"))
			e.bundles.store("prj_1", app, shaA, "flow-"+id+"-1", digest)
		}
		e.finish("flow-wi_app_1-1", shaA, webReceipt("app_2", shaA, digest2))
		e.finish("flow-wi_app_2-1", shaA, webReceipt("app_1", shaA, digest1))
		return e
	}

	t.Run("receipts swapped between items are refused", func(t *testing.T) {
		e := swapped(t, digestD, digestE)
		e.refused("wi_app_1", "ready", "build", domain.ErrGateSubjectRefused, "Combine has no build of prj_1/app_1 from job flow-wi_app_1-1")
		e.refused("wi_app_2", "ready", "build", domain.ErrGateSubjectRefused, "Combine has no build of prj_1/app_2 from job flow-wi_app_2-1")
	})

	t.Run("the receipt's ref is opaque and never picks the target", func(t *testing.T) {
		// With identical bytes only the ref differs: each item still gets its
		// own job's target, which Combine's receipt for that job confirms.
		e := swapped(t, digestD, digestD)
		for _, app := range []string{"app_1", "app_2"} {
			e.must(e.move("wi_"+app, "ready"))
			g := e.gate("wi_" + app).Subject
			if g == nil || g.Action["project_id"] != "prj_1" || g.Action["app_id"] != app || g.Action["source_sha"] != shaA || g.Action["digest"] != digestD {
				t.Fatalf("subject of %s = %+v", app, g)
			}
		}
	})

	t.Run("a build that does not fit the item is refused", func(t *testing.T) {
		for _, tc := range []struct {
			name, why string
			want      error
			break_    func(e *gateEnv)
		}{
			{"receipt of another sink type", `from a "blob-store" sink`, domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.finish("flow-wi_1-1", shaA, &domain.NexusSinkReceipt{Type: "blob-store", Ref: "x", Digest: digestD})
			}},
			{"no receipt", "has no receipt", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.nexus.states["flow-wi_1-1"] = domain.NexusJobStatus{State: domain.NexusJobDone, Commit: shaA}
				e.finish("flow-wi_1-1", shaA, nil)
			}},
			{"still running", "is running, not done", domain.ErrGateSubjectRefused, func(*gateEnv) {}},
			{"another commit than asked for", "but Flow asked for", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.finish("flow-wi_1-1", shaB, webReceipt("app_1", shaB, digestD))
			}},
			{"no commit from Nexus", "did not report the commit", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.nexus.states["flow-wi_1-1"] = domain.NexusJobStatus{State: domain.NexusJobDone}
				e.finish("flow-wi_1-1", "", webReceipt("app_1", shaA, digestD))
			}},
			{"Combine has no builds of the app", "Combine has no build of prj_1/app_1 from job flow-wi_1-1", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.bundles.receipts = nil // 404 not_found, as after a cleanup
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
			{"no access to the builds", "Flow has no access", domain.ErrPermissionDenied, func(e *gateEnv) {
				e.bundles.builds = answerCode(http.StatusForbidden, "forbidden")
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
			{"the builds list is down", "HTTP 503", domain.ErrRuntimeUnavailable, func(e *gateEnv) {
				e.bundles.builds = answerCode(http.StatusServiceUnavailable, "not_found")
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
			{"another app", "but the item releases prj_1/app_2", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
				e.fields("wi_1", map[string]any{"app": "app_2"})
			}},
			{"another project", "but the item releases prj_2/app_1", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
				e.fields("wi_1", map[string]any{"project": "prj_2"})
			}},
			{"no app on the item", `app_id "" is empty`, domain.ErrGateSubjectRefused, func(e *gateEnv) { e.fields("wi_1", map[string]any{"app": nil}) }},
			{"Combine has another job's build only", "Combine has no build", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.bundles.receipts = nil
				e.bundles.store("prj_1", "app_1", shaA, "job-other", digestD)
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
			{"Combine has another digest", "Combine has no build", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestE))
			}},
			{"Combine cannot list builds", "not found, or Flow may not see it", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.bundles.builds = func(w http.ResponseWriter) { http.Error(w, "404 page not found", http.StatusNotFound) }
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
			{"no access to the revision", "Flow has no access", domain.ErrPermissionDenied, func(e *gateEnv) {
				e.bundles.promotion = answerCode(http.StatusForbidden, "forbidden")
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
			{"the revision's project is hidden", "Flow may not see it", domain.ErrGateSubjectRefused, func(e *gateEnv) {
				e.bundles.promotion = answerCode(http.StatusNotFound, "not_found")
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
			{"Combine is down", "HTTP 503", domain.ErrRuntimeUnavailable, func(e *gateEnv) {
				e.bundles.promotion = answerCode(http.StatusServiceUnavailable, "")
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e := newGateEnv(t, open, bundleSubject(), 1)
				e.item("wi_1", fmt.Sprintf(`{"project":"prj_1","app":"app_1","channel":"live","source":%q,"sink":"web-bundle","target":"prj_1/app_1"}`, shaA))
				e.must(e.move("wi_1", "build"))
				e.bundles.store("prj_1", "app_1", shaA, "flow-wi_1-1", digestD)
				tc.break_(e)
				e.refused("wi_1", "ready", "build", tc.want, tc.why)
			})
		}
	})

	t.Run("a build not submitted by commit is refused", func(t *testing.T) {
		// Nexus, the receipt and Combine all agree on the commit, but Flow
		// never asked for it.
		for _, ref := range []string{"main", "", shaA[:12], strings.ToUpper(shaA)} {
			t.Run("ref "+ref, func(t *testing.T) {
				e := newGateEnv(t, open, bundleSubject(), 1)
				e.item("wi_1", fmt.Sprintf(`{"project":"prj_1","app":"app_1","channel":"live","source":%q,"sink":"web-bundle","target":"prj_1/app_1"}`, ref))
				e.must(e.move("wi_1", "build"))
				e.bundles.store("prj_1", "app_1", shaA, "flow-wi_1-1", digestD)
				e.finish("flow-wi_1-1", shaA, webReceipt("app_1", shaA, digestD))
				e.refused("wi_1", "ready", "build", domain.ErrGateSubjectRefused, "submit the build by commit")
			})
		}
	})

	t.Run("a newer build that failed hides the older one", func(t *testing.T) {
		e := newGateEnv(t, open, bundleSubject(), 1)
		e.built("wi_1", "app_1", shaA, digestD)
		e.must(e.move("wi_1", "again"))
		e.must(e.move("wi_1", "build"))
		e.must(e.svc.HandleNexusEvent(e.ctx, workflow.NexusEvent{Type: workflow.NexusEventFinished,
			Data: workflow.NexusEventData{JobID: "flow-wi_1-2", State: domain.NexusJobFailed}}))
		e.nexus.states["flow-wi_1-2"] = domain.NexusJobStatus{State: domain.NexusJobFailed}
		e.refused("wi_1", "ready", "build", domain.ErrGateSubjectRefused, "job flow-wi_1-2, is failed")
	})

	t.Run("sync and gate entry read a missed receipt from Nexus", func(t *testing.T) {
		e := newGateEnv(t, open, bundleSubject(), 1)
		for _, id := range []string{"wi_1", "wi_2"} {
			e.item(id, fmt.Sprintf(`{"project":"prj_1","app":"app_1","channel":"live","source":%q,"sink":"web-bundle","target":"prj_1/app_1"}`, shaA))
			e.must(e.move(id, "build"))
			job := "flow-" + id + "-1"
			e.bundles.store("prj_1", "app_1", shaA, job, digestD)
			e.nexus.states[job] = domain.NexusJobStatus{ID: job, State: domain.NexusJobDone, Build: true, ArtifactsCollected: true,
				Commit: shaA, SinkReceipt: webReceipt("app_1", shaA, digestD)}
		}
		_, _, jobs, err := e.svc.SyncNexusJobs(e.ctx, "wi_1")
		e.must(err)
		if len(jobs) != 1 || jobs[0].Commit != shaA || jobs[0].SinkReceipt == nil {
			t.Fatalf("synced jobs = %+v", jobs[0])
		}
		e.must(e.move("wi_1", "ready"))
		e.must(e.move("wi_2", "ready"))
	})

	t.Run("a stored build is a target without a build", func(t *testing.T) {
		e := newGateEnv(t, open, storedSubject(), 1)
		e.bundles.store("prj_1", "app_1", shaB, "job-new", digestE)
		e.bundles.store("prj_1", "app_1", shaA, "job-old", digestD) // on the second page
		e.item("wi_1", `{"project":"prj_1","app":"app_1","channel":"live","old_source":"`+shaA+`","old_digest":"`+digestD+`"}`)
		e.must(e.move("wi_1", "stored"))
		if g := e.gate("wi_1").Subject; g.Action["digest"] != digestD || g.Action["source_sha"] != shaA || g.Action["expected_prior_revision"] != "0" {
			t.Fatalf("subject = %+v", g)
		}
		e.item("wi_2", `{"project":"prj_1","app":"app_1","channel":"live","old_source":"`+shaB+`","old_digest":"`+digestD+`"}`)
		e.refused("wi_2", "stored", "new", domain.ErrGateSubjectRefused, "Combine has no build")
		e.item("wi_3", `{"project":"prj_1","app":"app_1","channel":"live","old_digest":"`+digestD+`"}`)
		e.refused("wi_3", "stored", "new", domain.ErrGateSubjectRefused, "needs source_sha")
	})

	t.Run("another kind needs nothing of web bundles", func(t *testing.T) {
		image := "sha256:" + digestD
		cfg := &domain.GateSubjectConfig{Kind: "container-image-deploy", Ref: "{{field.image_digest}}", Details: []domain.GateSubjectDetail{
			{Key: "destination", Label: "Destination", Value: "{{field.cluster}} / sample"}}}
		e := newGateEnv(t, open, cfg, 1)
		if tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g"); err != nil || !reflect.DeepEqual(tmpl.Steps[2].Approval.Subject, cfg) {
			t.Fatalf("stored config = %+v, %v", tmpl.Steps[2].Approval, err)
		}
		e.svc = workflow.New(e.store, nil, evaluators.New())
		e.item("wi_1", `{"image_digest":"`+image+`","cluster":"a"}`)
		e.must(e.move("wi_1", "stored"))
		old := e.gate("wi_1").Subject
		if old.Ref != image || len(old.Details) != 1 || old.Details[0].Value != "a / sample" {
			t.Fatalf("subject = %+v", old)
		}
		_, err := e.svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_1", CallerID: "bob"})
		e.must(err)
		e.fields("wi_1", map[string]any{"cluster": "b"})
		e.must(e.move("wi_1", "stored"))
		if _, err := e.approve("wi_1", "ann", old.Digest); !errors.Is(err, domain.ErrGateSubjectMismatch) {
			t.Fatalf("same image, other cluster: %v", err)
		}
		_, err = e.approve("wi_1", "ann", e.gate("wi_1").Subject.Digest)
		e.must(err)
		e.at("wi_1", "done")
		e.item("wi_2", `{"image_digest":"v1.2.3","cluster":"a"}`)
		e.refused("wi_2", "stored", "new", domain.ErrGateSubjectRefused, "not a full commit SHA")
		e.item("wi_3", `{"image_digest":"`+image+`"}`)
		e.refused("wi_3", "stored", "new", domain.ErrGateSubjectRefused, `field "cluster"`)
	})

	t.Run("a kind nothing can check is refused", func(t *testing.T) {
		e := newGateEnv(t, open, bundleSubject(), 1)
		e.svc = workflow.New(e.store, nil, evaluators.New())
		e.item("wi_1", bundleFields)
		e.refused("wi_1", "stored", "new", domain.ErrGateSubjectRefused, "nothing configured")
	})

	t.Run("an item that was at the gate before it had a subject", func(t *testing.T) {
		e := newGateEnv(t, open, nil, 2)
		e.item("wi_1", bundleFields)
		e.must(e.move("wi_1", "stored"))
		_, err := e.approve("wi_1", "ann", "")
		e.must(err)
		tmpl, err := e.store.GetTemplate(e.ctx, "tpl_g")
		e.must(err)
		tmpl.Steps[2].Approval.Subject = storedSubject()
		e.must(e.store.UpdateTemplate(e.ctx, tmpl))
		if d := e.gate("wi_1"); d.CanApprove || !d.CanReject || d.Subject != nil {
			t.Fatalf("decisions = %+v", d)
		}
		if _, err := e.approve("wi_1", "bob", ""); !errors.Is(err, domain.ErrGateSubjectRefused) {
			t.Fatalf("approve: %v", err)
		}
		_, err = e.svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_1", CallerID: "bob"})
		e.must(err)
		e.at("wi_1", "new")
	})

	t.Run("the digest covers every part of the action", func(t *testing.T) {
		base := domain.GateSubject{Kind: "k", Ref: shaA, Details: []domain.GateSubjectDetail{{Key: "a", Label: "A", Value: "1"}}, Action: map[string]string{"x": "1", "y": "2"}}
		seen := map[string]string{base.ComputeDigest(): "base"}
		for name, change := range map[string]func(*domain.GateSubject){
			"kind":   func(g *domain.GateSubject) { g.Kind = "l" },
			"ref":    func(g *domain.GateSubject) { g.Ref = shaB },
			"key":    func(g *domain.GateSubject) { g.Details[0].Key = "b" },
			"label":  func(g *domain.GateSubject) { g.Details[0].Label = "B" },
			"value":  func(g *domain.GateSubject) { g.Details[0].Value = "2" },
			"action": func(g *domain.GateSubject) { g.Action["y"] = "3" },
			"input":  func(g *domain.GateSubject) { g.Action["z"] = "" },
		} {
			g := base
			g.Details = append([]domain.GateSubjectDetail(nil), base.Details...)
			g.Action = maps.Clone(base.Action)
			change(&g)
			if other, dup := seen[g.ComputeDigest()]; dup {
				t.Errorf("%s has the digest of %s", name, other)
			}
			seen[g.ComputeDigest()] = name
		}
	})
}

// found returns the IDs of the items a subject filter finds, sorted by ID.
func (e *gateEnv) found(kind string, action ...string) string {
	e.Helper()
	f := domain.WorkItemSearchFilter{InstanceIDs: []string{"ins_g"}, SubjectKind: kind, Limit: 50}
	for _, a := range action {
		k, v, _ := strings.Cut(a, ":")
		f.SubjectAction = append(f.SubjectAction, domain.SubjectActionInput{Key: k, Value: v})
	}
	items, err := e.store.SearchWorkItems(e.ctx, f)
	e.must(err)
	n, err := e.store.CountWorkItems(e.ctx, f)
	e.must(err)
	if n != len(items) {
		e.Fatalf("%s %v: count %d, %d items", kind, action, n, len(items))
	}
	ids := []string{}
	for _, w := range items {
		ids = append(ids, w.ID)
	}
	slices.Sort(ids)
	return strings.Join(ids, " ")
}

// enter puts an item at the gate with a subject of kind and action.
func (e *gateEnv) enter(id, kind string, action map[string]string) {
	e.Helper()
	gate := "stp_gate"
	g := &domain.GateSubject{ID: fmt.Sprintf("gsub_%s_%d", id, e.visits), WorkItemID: id, StepID: gate, Kind: kind, Ref: shaA, Action: action}
	e.visits++
	g.Digest = g.ComputeDigest()
	_, err := e.store.PatchWorkItem(e.ctx, id, &domain.WorkItemPatch{CurrentStepID: &gate, GateSubject: g})
	e.must(err)
}

func (e *gateEnv) leave(id string) {
	e.Helper()
	step := "stp_new"
	_, err := e.store.PatchWorkItem(e.ctx, id, &domain.WorkItemPatch{CurrentStepID: &step})
	e.must(err)
}

// RunGateSubjectSearch checks that items are found by the subject of their
// current gate visit.
func RunGateSubjectSearch(t *testing.T, open func(t *testing.T) domain.Store) {
	e := newGateEnv(t, open, bundleSubject(), 1)
	long, maxValue := strings.Repeat("v", domain.MaxSubjectActionValue+1), strings.Repeat("v", domain.MaxSubjectActionValue)
	for _, id := range []string{"wi_1", "wi_2", "wi_3", "wi_4", "wi_5"} {
		e.item(id, "{}")
	}
	e.enter("wi_1", "release", map[string]string{"project_id": "p1", "app_id": "a1", "url": "https://x:1/a,b", "empty": "", "long": long, "max": maxValue, "nul": "a\x00b"})
	e.enter("wi_2", "release", map[string]string{"project_id": "p1", "app_id": "a2"})
	e.enter("wi_3", "deploy", map[string]string{"project_id": "p2", "app_id": "a1"})
	e.enter("wi_4", "release", nil)

	check := func(want, kind string, action ...string) {
		t.Helper()
		if got := e.found(kind, action...); got != want {
			t.Errorf("%q %.80q found %q, want %q", kind, action, got, want)
		}
	}
	check("wi_1 wi_2 wi_4", "release")
	check("wi_3", "deploy")
	check("", "Release")
	check("wi_1 wi_2", "", "project_id:p1")
	check("wi_1 wi_3", "", "app_id:a1")
	check("wi_1", "", "project_id:p1", "app_id:a1")
	check("wi_1", "release", "app_id:a1")
	check("", "release", "project_id:p2", "app_id:a1")
	check("", "", "project_id:p1", "project_id:p2")
	check("", "", "app_id:p1") // the value of another key
	check("wi_1", "", "url:https://x:1/a,b")
	check("wi_1", "", "empty:")
	check("", "", "missing:")
	check("wi_1", "", "max:"+maxValue)
	check("", "", "long:"+long)
	// What a search cannot name is still saved.
	if g, err := e.store.LatestGateSubject(e.ctx, "wi_1", "stp_gate"); err != nil || g.Action["long"] != long || g.Action["nul"] != "a\x00b" {
		t.Errorf("saved subject = %+v, %v", g, err)
	}

	// Only the current visit counts.
	e.leave("wi_1")
	check("wi_2 wi_4", "release")
	check("", "", "project_id:p1", "app_id:a1")
	e.enter("wi_1", "release", map[string]string{"project_id": "p1", "app_id": "a9"})
	check("", "", "project_id:p1", "app_id:a1")
	check("wi_1", "", "project_id:p1", "app_id:a9")
}

// RunGateSubjectBackfill checks that subjects saved before migration 059 are
// found after it. db is the database open opens.
func RunGateSubjectBackfill(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store) {
	e := newGateEnv(t, open, bundleSubject(), 1)
	for _, id := range []string{"wi_1", "wi_2", "wi_3"} {
		e.item(id, "{}")
	}
	long := strings.Repeat("v", 5000)
	e.enter("wi_1", "release", map[string]string{"project_id": "p1", "app_id": `a"<1>é`, "empty": "", "long": long})
	e.enter("wi_2", "release", nil)
	e.enter("wi_3", "release", map[string]string{"nul": "a\x00b"})
	for _, q := range append(slices.Clone(forgetSince063), `DROP INDEX idx_gate_subjects_kind`, `DROP TABLE gate_subject_actions`,
		`ALTER TABLE workflow_instances DROP COLUMN max_wip`, `DROP TABLE worker_runs`, `ALTER TABLE worker_spawn_queue DROP COLUMN readmitted_candidates`, `DELETE FROM goose_db_version WHERE version_id >= 59`) {
		if _, err := db.Exec(UndoSQL(db, q)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	e.store = open(t)
	for _, tc := range [][]string{{"wi_1", "project_id:p1", `app_id:a"<1>é`}, {"wi_1", "empty:"}, {"", "long:" + long}, {"wi_1 wi_2 wi_3"}} {
		if got := e.found("release", tc[1:]...); got != tc[0] {
			t.Errorf("%.80q found %q, want %q", tc[1:], got, tc[0])
		}
	}
}
