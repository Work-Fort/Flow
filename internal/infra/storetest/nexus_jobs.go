// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunNexusJobs runs the NexusStore contract tests.
func RunNexusJobs(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp_build", TemplateID: "tpl", Key: "build", Name: "B", Type: domain.StepTypeTask}},
	}))
	must(s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}))
	must(s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_1", InstanceID: "ins", Title: "x", CurrentStepID: "stp_build", Priority: domain.PriorityNormal}))

	j := &domain.NexusJob{
		JobID: "flow-wi_1-1", WorkItemID: "wi_1", InstanceID: "ins", Seq: 1, WaitStepID: "stp_build",
		OnSuccess: "ok", OnFailure: "bad", Build: true, Spec: json.RawMessage(`{"id":"flow-wi_1-1"}`),
		State: domain.NexusJobSubmitting, Owner: "sub-ann", OwnerKind: "user", NexusURL: "https://broker.example",
	}
	must(s.CreateNexusJob(ctx, j))
	if err := s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_1-1", WorkItemID: "wi_1", InstanceID: "ins", Seq: 2, WaitStepID: "s", State: "x"}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate job id: %v, want ErrAlreadyExists", err)
	}
	if err := s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_2-1", WorkItemID: "wi_2", InstanceID: "ins", Seq: 1, WaitStepID: "s", State: "x"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("job of a missing item: %v, want ErrNotFound", err)
	}

	got, err := s.GetNexusJob(ctx, "flow-wi_1-1")
	must(err)
	if got.ArtifactsKnown || got.Artifacts != nil || string(got.Spec) != `{"id":"flow-wi_1-1"}` || !got.Build || got.OnSuccess != "ok" {
		t.Fatalf("stored job = %+v", got)
	}

	if got.ArtifactPolicy != nil {
		t.Fatalf("policy of a job without one = %+v", got.ArtifactPolicy)
	}

	got.State, got.WebURL, got.ArtifactsKnown = domain.NexusJobDone, "https://nexus.example/#/job/flow-wi_1-1", true
	got.Artifacts = []domain.NexusArtifact{{Name: "bin/tool", Bytes: 42, SHA256: "ab"}}
	got.Transitioned = true
	// An update never changes the owner or where the job is.
	got.Owner, got.OwnerKind, got.NexusURL = "evil", "agent", "https://evil.example"
	must(s.UpdateNexusJob(ctx, got))
	again, err := s.GetNexusJob(ctx, "flow-wi_1-1")
	must(err)
	if again.State != domain.NexusJobDone || !reflect.DeepEqual(again.Artifacts, got.Artifacts) || !again.Transitioned || again.Settled ||
		again.Owner != "sub-ann" || again.OwnerKind != "user" || again.NexusURL != "https://broker.example" {
		t.Fatalf("updated job = %+v", again)
	}

	// A known empty list stays known.
	must(s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_1-2", WorkItemID: "wi_1", InstanceID: "ins", Seq: 2, WaitStepID: "stp_build",
		State: domain.NexusJobDone, ArtifactsKnown: true, Settled: true}))
	empty, err := s.GetNexusJob(ctx, "flow-wi_1-2")
	must(err)
	if !empty.ArtifactsKnown || len(empty.Artifacts) != 0 || empty.NexusURL != "" {
		t.Fatalf("empty artifact list = %+v", empty)
	}

	// The artifact policy round-trips through create and update.
	yes := true
	policy := &domain.NexusArtifactPolicy{Attach: []string{"*.apk", "dist/*.aab"}, AllowTypes: []string{"application/*"}, MaxBytes: 1 << 20, IncludeDefaults: &yes}
	must(s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_1-3", WorkItemID: "wi_1", InstanceID: "ins", Seq: 3, WaitStepID: "stp_build",
		State: domain.NexusJobSubmitting, ArtifactPolicy: policy, Settled: true}))
	withPolicy, err := s.GetNexusJob(ctx, "flow-wi_1-3")
	must(err)
	if !reflect.DeepEqual(withPolicy.ArtifactPolicy, policy) {
		t.Fatalf("stored policy = %+v, want %+v", withPolicy.ArtifactPolicy, policy)
	}
	withPolicy.ArtifactPolicy = &domain.NexusArtifactPolicy{Attach: []string{"*.ipa"}}
	must(s.UpdateNexusJob(ctx, withPolicy))
	if again, err := s.GetNexusJob(ctx, "flow-wi_1-3"); err != nil || !reflect.DeepEqual(again.ArtifactPolicy, withPolicy.ArtifactPolicy) {
		t.Fatalf("updated policy = %+v, %v", again, err)
	}
	withPolicy.ArtifactPolicy = nil
	must(s.UpdateNexusJob(ctx, withPolicy))
	if again, err := s.GetNexusJob(ctx, "flow-wi_1-3"); err != nil || again.ArtifactPolicy != nil {
		t.Fatalf("cleared policy = %+v, %v", again, err)
	}

	list, err := s.ListNexusJobsByWorkItem(ctx, "wi_1")
	must(err)
	if len(list) != 3 || list[0].Seq != 1 || list[1].Seq != 2 || list[2].Seq != 3 {
		t.Fatalf("jobs of wi_1 = %+v", list)
	}
	open1, err := s.ListUnsettledNexusJobs(ctx)
	must(err)
	if len(open1) != 1 || open1[0].JobID != "flow-wi_1-1" {
		t.Fatalf("unsettled = %+v", open1)
	}
	if n, err := s.CountNexusJobs(ctx); err != nil || n != 3 {
		t.Fatalf("count = %d, %v", n, err)
	}
	if err := s.UpdateNexusJob(ctx, &domain.NexusJob{JobID: "nope"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	if _, err := s.GetNexusJob(ctx, "nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}

	last, err := s.LastNexusWebhookEvent(ctx, "wh_a")
	must(err)
	if last != "" {
		t.Fatalf("last of empty = %q", last)
	}
	for _, id := range []string{"msg_a_000000000009", "msg_a_000000000010", "msg_a_000000000002"} {
		must(s.RecordNexusWebhookEvent(ctx, "wh_a", id, "job.started"))
	}
	must(s.RecordNexusWebhookEvent(ctx, "wh_a", "msg_a_000000000010", "job.started"))
	must(s.RecordNexusWebhookEvent(ctx, "wh_b", "msg_b_000000000099", "job.finished"))
	if last, err = s.LastNexusWebhookEvent(ctx, "wh_a"); err != nil || last != "msg_a_000000000010" {
		t.Fatalf("last of wh_a = %q, %v", last, err)
	}
	for id, want := range map[string]bool{"msg_a_000000000009": true, "msg_a_000000000011": false, "msg_b_000000000099": false} {
		if has, err := s.HasNexusWebhookEvent(ctx, "wh_a", id); err != nil || has != want {
			t.Fatalf("has %s = %v, %v", id, has, err)
		}
	}

	// Jobs of the item's worker share the numbering but not the list.
	if n, err := s.NextNexusJobSeq(ctx, "wi_none"); err != nil || n != 1 {
		t.Fatalf("first number = %d, %v", n, err)
	}
	seq, err := s.NextNexusJobSeq(ctx, "wi_1")
	must(err)
	if seq != 4 {
		t.Fatalf("next number = %d, want 4", seq)
	}
	hooks, err := s.ListNexusJobsByWorkItem(ctx, "wi_1")
	must(err)
	must(s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_1-4", WorkItemID: "wi_1", InstanceID: "ins", Seq: seq,
		WaitStepID: "stp_build", State: domain.NexusJobSubmitting, WorkerRun: true,
		Profile: "go-xl", IdempotencyKey: "key-1", RequestHash: "h1", SpawnAttemptID: "spa_1"}))
	if after, err := s.ListNexusJobsByWorkItem(ctx, "wi_1"); err != nil || len(after) != len(hooks) {
		t.Fatalf("transition jobs = %d, %v, want %d", len(after), err, len(hooks))
	}
	if runs, err := s.ListWorkerNexusJobs(ctx, "wi_1"); err != nil || len(runs) != 1 || runs[0].JobID != "flow-wi_1-4" || !runs[0].WorkerRun {
		t.Fatalf("worker jobs = %+v, %v", runs, err)
	}
	// An idempotency key belongs to one job of the item; no key is no key.
	byKey, err := s.GetWorkerNexusJobByKey(ctx, "wi_1", "key-1")
	must(err)
	if byKey.JobID != "flow-wi_1-4" || byKey.Profile != "go-xl" || byKey.IdempotencyKey != "key-1" || byKey.RequestHash != "h1" || byKey.SpawnAttemptID != "spa_1" {
		t.Fatalf("job by key = %+v", byKey)
	}
	for _, q := range [][2]string{{"wi_1", "key-2"}, {"wi_1", ""}, {"wi_none", "key-1"}} {
		if j, err := s.GetWorkerNexusJobByKey(ctx, q[0], q[1]); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("job by key %v = %+v, %v", q, j, err)
		}
	}
	if err := s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_1-5", WorkItemID: "wi_1", InstanceID: "ins", Seq: 5,
		WaitStepID: "stp_build", State: domain.NexusJobSubmitting, WorkerRun: true, IdempotencyKey: "key-1"}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("second job with the same key: %v", err)
	}
	if n, err := s.NextNexusJobSeq(ctx, "wi_1"); err != nil || n != 5 {
		t.Fatalf("number after a worker job = %d, %v", n, err)
	}
}

// RunNexusJobURLMigration checks that migration 074 keeps the jobs from before
// it, at the default Nexus. db is a connection to the database of open, and down
// runs the down migrations to a version.
func RunNexusJobURLMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store, down func(version int64) error) {
	s, ctx := open(t), context.Background()
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp", TemplateID: "tpl", Key: "build", Name: "B", Type: domain.StepTypeTask}}}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}))
	must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_1", InstanceID: "ins", Title: "x", CurrentStepID: "stp", Priority: domain.PriorityNormal}))
	must(t, s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_1-1", WorkItemID: "wi_1", InstanceID: "ins", Seq: 1,
		WaitStepID: "stp", State: domain.NexusJobDone, NexusURL: "https://broker.example"}))

	must(t, down(73))
	if _, err := db.Exec(`SELECT nexus_url FROM nexus_jobs`); err == nil {
		t.Fatal("nexus_url is still there after the migration was undone")
	}
	got, err := open(t).GetNexusJob(ctx, "flow-wi_1-1")
	if err != nil || got.State != domain.NexusJobDone || got.NexusURL != "" {
		t.Fatalf("job from before the migration = %+v, %v", got, err)
	}
}

// RunNexusJobScopeMigration checks that migration 076 invents no project or
// attempt for the jobs from before it, and takes out of the items what earlier
// versions copied from their jobs, and nothing else.
func RunNexusJobScopeMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store, down func(version int64) error) {
	s, ctx := open(t), context.Background()
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp", TemplateID: "tpl", Key: "build", Name: "B", Type: domain.StepTypeTask}}}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}))
	for id, fields := range map[string]string{
		"wi_1": `{"keep":"x","nexus_job_id":"flow-wi_1-1","nexus_job_state":"failed","nexus_job_error":"s3cret","nexus_job_url":"https://n/1","nexus_job_owner":"user:u",
			"nexus_artifacts":[{"name":"a"}],"nexus_sink_receipt":{"digest":"d"},"last_hook_error":"nexus submit_job: s3cret"}`,
		"wi_2": `{"last_hook_error":"combine merge_pr: conflict"}`,
	} {
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: "x", CurrentStepID: "stp", Priority: domain.PriorityNormal, Fields: json.RawMessage(fields)}))
	}
	must(t, s.CreateNexusJob(ctx, &domain.NexusJob{JobID: "flow-wi_1-1", WorkItemID: "wi_1", InstanceID: "ins", Seq: 1,
		WaitStepID: "stp", State: domain.NexusJobFailed, Error: "s3cret", HiveProjectID: "prj_h", Attempt: 1}))

	must(t, down(75))
	if _, err := db.Exec(`SELECT hive_project_id FROM nexus_jobs`); err == nil {
		t.Fatal("hive_project_id is still there after the migration was undone")
	}
	s = open(t)
	j, err := s.GetNexusJob(ctx, "flow-wi_1-1")
	if err != nil || j.HiveProjectID != "" || j.Attempt != 0 || j.Error != "s3cret" {
		t.Fatalf("job from before the migration = %+v, %v", j, err)
	}
	for id, want := range map[string]map[string]any{
		"wi_1": {"keep": "x", "nexus_job_id": "flow-wi_1-1", "nexus_job_state": "failed"},
		"wi_2": {"last_hook_error": "combine merge_pr: conflict"},
	} {
		w, err := s.GetWorkItem(ctx, id)
		must(t, err)
		var got map[string]any
		must(t, json.Unmarshal(w.Fields, &got))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("fields of %s = %v, want %v", id, got, want)
		}
	}
}
