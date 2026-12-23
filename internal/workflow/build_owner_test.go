// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestWithSinkOwner(t *testing.T) {
	ann := &domain.TransitionHistory{TriggeredBy: "ann", PrincipalKind: ApproverUser, Principal: "sub-ann"}
	by := func(kind, principal string) *domain.TransitionHistory {
		return &domain.TransitionHistory{TriggeredBy: "x", PrincipalKind: kind, Principal: principal}
	}
	const sink = `"output_sink":{"type":"web-bundle"}`
	for _, tc := range []struct {
		name, spec string
		rec        *domain.TransitionHistory
		want       string // owner in the result; "" is a refusal
	}{
		{"none given", `{` + sink + `}`, ann, "user:sub-ann"},
		{"another one given", `{"owner":"agent:x","owner_kind":"agent",` + sink + `}`, ann, "user:sub-ann"},
		{"another spelling", `{"Owner":"agent:x","ownerKind":"agent","OutputSink":{}}`, ann, "user:sub-ann"},
		{"agent", `{` + sink + `}`, by(ApproverAgent, "agt"), "agent:agt"},
		{"no sink", `{"owner":"team"}`, by("", ""), "team"},
		{"null sink", `{"owner":"team","output_sink":null}`, by("", ""), "team"},
		{"nobody", `{"owner":"user:sub-ann",` + sink + `}`, by("", ""), ""},
		{"tester", `{` + sink + `}`, by(ApproverExternal, "tester:s"), ""},
		{"service", `{` + sink + `}`, by(ApproverService, "service-flow"), ""},
		{"unknown kind", `{` + sink + `}`, by("", "agt"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, owner, err := withSinkOwner(json.RawMessage(tc.spec), tc.rec)
			if tc.want == "" {
				if err == nil || out != nil || owner != (Approver{}) {
					t.Fatalf("got %s, %+v, %v; want a refusal", out, owner, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(out, &doc); err != nil {
				t.Fatal(err)
			}
			if doc["owner"] != tc.want {
				t.Errorf("owner = %v, want %s", doc["owner"], tc.want)
			}
			if owner.Kind != "" {
				for k := range doc {
					if c := jobKey(k); k != "owner" && (c == "owner" || c == "ownerkind") {
						t.Errorf("%s is left in %s", k, out)
					}
				}
			} else if string(out) != tc.spec {
				t.Errorf("a job without a sink changed: %s", out)
			}
		})
	}
}

// The merge event of a pull request may move the item before the merge call
// returns. It still counts for who merged it through Flow, and for nobody when
// Flow did not merge that commit.
func TestFlowMerger(t *testing.T) {
	ctx := context.Background()
	ann := Approver{Kind: ApproverUser, Principal: "sub-ann"}
	merge := func(f *commitFixture) error {
		_, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge", CallerIDs: []string{"ann"}, Caller: ann})
		return err
	}
	f := newCommitFixture(t)
	pr := f.forge.pr
	if got := f.svc.flowMerger(ctx, "wi_pr", &pr); got != (Approver{}) {
		t.Fatalf("before the merge: %+v", got)
	}
	f.forge.mergeErr = errors.New("refused")
	if err := merge(f); err == nil {
		t.Fatal("the refused merge moved the item")
	}
	if got := f.svc.flowMerger(ctx, "wi_pr", &pr); got != (Approver{}) {
		t.Fatalf("after a refused merge: %+v", got)
	}
	f.forge.mergeErr = nil
	if err := merge(f); err != nil {
		t.Fatal(err)
	}
	if got := f.svc.flowMerger(ctx, "wi_pr", &pr); got != ann {
		t.Fatalf("after the merge: %+v", got)
	}
	hist, err := f.store.GetTransitionHistory(ctx, "wi_pr")
	if err != nil || hist[len(hist)-1].Principal != "sub-ann" || hist[len(hist)-1].PrincipalKind != ApproverUser {
		t.Fatalf("history = %+v, %v", hist, err)
	}
	other := pr
	other.HeadSHA = sha2Pushed
	if got := f.svc.flowMerger(ctx, "wi_pr", &other); got != (Approver{}) {
		t.Fatalf("another head: %+v", got)
	}
	other = pr
	other.Number++
	if got := f.svc.flowMerger(ctx, "wi_pr", &other); got != (Approver{}) {
		t.Fatalf("another pull request: %+v", got)
	}
}

// A job an older Flow recorded with the owner of its job document is not sent.
func TestSyncRefusesSinkJobWithoutRecordedOwner(t *testing.T) {
	ctx := context.Background()
	f := newNexusFixture(t, buildHook)
	job := &domain.NexusJob{JobID: nexusJobID("wi_abc123", 1), WorkItemID: "wi_abc123", InstanceID: "ins_nx", Seq: 1,
		WaitStepID: f.item.CurrentStepID, State: domain.NexusJobSubmitFailed,
		Spec: json.RawMessage(`{"id":"flow-wi_abc123-1","owner":"user:evil","output_sink":{"type":"web-bundle"}}`)}
	if err := f.store.CreateNexusJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, _, jobs, _ := f.svc.SyncNexusJobs(ctx, "wi_abc123")
		if len(jobs) != 1 || jobs[0].State != domain.NexusJobSubmitFailed || !strings.Contains(jobs[0].Error, "no owner was recorded") {
			t.Fatalf("jobs = %+v", jobs)
		}
	}
	if n := len(f.nexus.submitted); n != 0 {
		t.Fatalf("submitted %d jobs", n)
	}
}

// The audit log keeps the owner Flow sent, and a refusal with its reason.
func TestSinkJobAudit(t *testing.T) {
	ctx := context.Background()
	const hook = `{"job":{"owner":"agent:x","build":{"profile":"web"},"output_sink":{"type":"web-bundle"}}}`
	for name, tc := range map[string]struct {
		caller Approver
		event  domain.AuditEventType
		want   []string
	}{
		"sent":    {Approver{Kind: ApproverUser, Principal: "sub-ann"}, domain.AuditEventNexusJobSubmitted, []string{`"owner":"sub-ann"`, `"owner_kind":"user"`}},
		"refused": {Approver{}, domain.AuditEventNexusJobSubmitFailed, []string{"needs a person or agent as its owner"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNexusFixture(t, hook)
			if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: f.item.ID, TransitionID: "trn_start", ActorAgentID: "ann", Caller: tc.caller}); err != nil {
				t.Fatal(err)
			}
			events, err := f.store.ListAuditEventsByWorkflow(ctx, f.inst)
			if err != nil {
				t.Fatal(err)
			}
			var payload string
			for _, e := range events {
				if e.Type == tc.event {
					payload = string(e.Payload)
				}
			}
			for _, w := range tc.want {
				if !strings.Contains(payload, w) {
					t.Errorf("payload %s lacks %s", payload, w)
				}
			}
			if sent := len(f.nexus.submitted); (sent == 1) != (name == "sent") {
				t.Errorf("submitted %d jobs", sent)
			}
		})
	}
}
