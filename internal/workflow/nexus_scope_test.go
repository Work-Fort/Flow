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

const (
	hiveA = "prj_hive_a"
	hiveB = "prj_hive_b"
)

var (
	jobLead = domain.JobViewer{Agent: true, Issuer: "urn:workfort:hive:agents", Subject: "lead-a"}
	leadB   = domain.JobViewer{Agent: true, Issuer: "urn:workfort:hive:agents", Subject: "lead-b"}
	peer    = domain.JobViewer{Issuer: "https://id.example", Subject: "peer"}
)

// isJobLead lets the lead of each project read its jobs.
func isJobLead(v domain.JobViewer, project string) bool {
	return v == jobLead && project == hiveA || v == leadB && project == hiveB
}

// failingScope fails the lookup of Hive projects.
type failingScope struct{ domain.Store }

func (failingScope) HiveProjectOf(context.Context, string) (string, error) {
	return "", errors.New("db down")
}

func (f *nexusFixture) setHook(t *testing.T, config string) {
	t.Helper()
	tmpl, err := f.store.GetTemplate(context.Background(), "tpl_nx")
	if err != nil {
		t.Fatal(err)
	}
	tmpl.IntegrationHooks[0].Config = json.RawMessage(config)
	if err := f.store.UpdateTemplate(context.Background(), tmpl); err != nil {
		t.Fatal(err)
	}
}

// TestJobScope_Submit: hook and worker jobs carry the Hive project of the
// instance's project, and the record keeps it.
func TestJobScope_Submit(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	f.route(t)
	f.move(t, "trn_start")
	if _, err := f.svc.RunWorkerJob(context.Background(), f.jobRequest()); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"flow-wi_abc123-1", "flow-wi_abc123-2"} {
		if got := f.nexus.submitted[i]["hive_project_id"]; got != hiveA {
			t.Errorf("%s was submitted for %v", id, got)
		}
		if j := f.job(t, id); j.HiveProjectID != hiveA || j.Attempt != 1 {
			t.Errorf("record of %s = %+v", id, j)
		}
	}
	// Another attempt and another project never replace the recorded ones.
	j := f.job(t, "flow-wi_abc123-1")
	applyNexusStatus(j, &domain.NexusJobStatus{State: "running", Attempt: 2, HiveProjectID: hiveB})
	j.HiveProjectID, j.Attempt = hiveB, 9
	if err := f.store.UpdateNexusJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if j := f.job(t, j.JobID); j.HiveProjectID != hiveA || j.Attempt != 1 {
		t.Errorf("record after an update = %+v", j)
	}
}

// TestJobScope_FailsClosed: without a verified project nothing is submitted,
// not even when a Hive project has the ID of the Flow project.
func TestJobScope_FailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*nexusFixture)
		want   error
	}{
		"no mapping":     {func(f *nexusFixture) { f.svc.WithHiveProjects(nil) }, domain.ErrValidation},
		"lookup failure": {func(f *nexusFixture) { f.svc.store = failingScope{f.store} }, domain.ErrRuntimeUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newWorkerJobFixture(t)
			f.route(t)
			tc.change(f)
			if _, err := f.svc.RunWorkerJob(context.Background(), f.jobRequest()); !errors.Is(err, tc.want) {
				t.Errorf("worker job: %v", err)
			}
			f.move(t, "trn_start")
			if j := f.job(t, "flow-wi_abc123-1"); j.State != domain.NexusJobSubmitFailed || len(f.nexus.submitted) != 0 {
				t.Errorf("job = %+v, submitted %v", j, f.nexus.submitted)
			}
		})
	}
}

// TestJobScope_Unconfirmed: a Nexus that ignores the project isn't trusted with
// the job.
func TestJobScope_Unconfirmed(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	f.route(t)
	f.nexus.dropProject = true
	if _, err := f.svc.RunWorkerJob(context.Background(), f.jobRequest()); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("worker job: %v", err)
	}
	f.move(t, "trn_start")
	if j := f.job(t, "flow-wi_abc123-2"); j.State != domain.NexusJobSubmitFailed {
		t.Errorf("job = %+v", j)
	}
}

// TestJobScope_ReservedKeys: nobody who edits a hook or a config chooses the
// project, at the first submit or a later one.
func TestJobScope_ReservedKeys(t *testing.T) {
	const id = "flow-wi_abc123-1"
	for _, key := range []string{"hive_project_id", "hiveProjectId", "HIVE_PROJECT_ID", "HiveProjectID", "hive-project-id"} {
		f, _ := newWorkerJobFixture(t)
		f.route(t)
		hook := `{"job":{"steps":[],"` + key + `":"` + hiveB + `"}}`
		if err := f.svc.CheckTemplateNexusURLs([]domain.IntegrationHook{{AdapterType: "nexus", Action: "submit_job", Config: json.RawMessage(hook)}}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s in a hook: %v", key, err)
		}
		if err := f.svc.CheckInstanceNexusURLs(&domain.WorkflowInstance{}, []domain.IntegrationConfig{{AdapterType: "nexus", Config: json.RawMessage(hook)}}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s in an instance: %v", key, err)
		}
		f.setHook(t, hook)
		f.move(t, "trn_start")
		if j := f.job(t, id); j.State != domain.NexusJobSubmitFailed || len(j.Spec) != 0 || !strings.Contains(j.Error, "can't be set") {
			t.Errorf("%s: job = %+v", key, j)
		}
		if _, _, _, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID); err == nil || len(f.nexus.submitted) != 0 {
			t.Errorf("%s: sync submitted %v, %v", key, f.nexus.submitted, err)
		}
	}

	f, _ := newWorkerJobFixture(t)
	f.route(t)
	f.setHook(t, `{"job":{"steps":[],"output_sink":{"type":"x","project_id":"`+hiveB+`"}}}`)
	f.move(t, "trn_start")
	if j := f.job(t, id); j.State != domain.NexusJobSubmitFailed || len(f.nexus.submitted) != 0 {
		t.Errorf("sink of another project: %+v", j)
	}
}

// TestJobScope_Retry: a stored job is checked again before each submit, and
// keeps its first project when its instance has moved.
func TestJobScope_Retry(t *testing.T) {
	const id = "flow-wi_abc123-1"
	ctx := context.Background()
	for name, tc := range map[string]struct {
		spec func(string) string
		want string
	}{
		"moved":    {func(s string) string { return s }, hiveA},
		"injected": {func(s string) string { return strings.Replace(s, hiveA, hiveB, 1) }, ""},
		"alias":    {func(s string) string { return strings.Replace(s, `{`, `{"hiveProjectId":"`+hiveB+`",`, 1) }, ""},
		"dropped":  {func(s string) string { return strings.Replace(s, `"hive_project_id":"`+hiveA+`",`, ``, 1) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newWorkerJobFixture(t)
			f.route(t)
			f.nexus.submitErr = errors.New("timeout")
			f.move(t, "trn_start")
			f.nexus.submitErr = nil
			f.moveTo(t, "prj_b")
			j := f.job(t, id)
			spec := tc.spec(string(j.Spec))
			if changed := spec != string(j.Spec); changed != (tc.want == "") {
				t.Fatalf("spec = %s", spec)
			}
			j.Spec = json.RawMessage(spec)
			if err := f.store.UpdateNexusJob(ctx, j); err != nil {
				t.Fatal(err)
			}
			_, _, _, _ = f.svc.SyncNexusJobs(ctx, f.item.ID)
			if tc.want == "" {
				if len(f.nexus.submitted) != 0 || f.job(t, id).State != domain.NexusJobSubmitFailed {
					t.Fatalf("submitted = %v", f.nexus.submitted)
				}
				return
			}
			if len(f.nexus.submitted) != 1 || f.nexus.submitted[0]["hive_project_id"] != tc.want || f.job(t, id).HiveProjectID != tc.want {
				t.Fatalf("submitted = %v", f.nexus.submitted)
			}
		})
	}
}

// TestDelegatedRead: Nexus decides for the viewer, against the job's first
// project and attempt, and Flow never reads the job itself instead.
func TestDelegatedRead(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	f.route(t)
	ctx := context.Background()
	f.move(t, "trn_start")
	const id = "flow-wi_abc123-1"
	art := f.nexus.artifact(id, "a.txt", []byte("ok"))
	f.nexus.finish(id, "running", []domain.NexusArtifact{art})
	read := func(v domain.JobViewer, item string) []error {
		_, e1 := f.svc.JobDetails(ctx, v, item, id)
		_, e2 := f.svc.JobLog(ctx, v, item, id, "", 5)
		_, e3 := f.svc.JobArtifactLink(ctx, v, item, id, "a.txt")
		return []error{e1, e2, e3}
	}
	check := func(what string, errs []error, want error) {
		t.Helper()
		for i, err := range errs {
			if !errors.Is(err, want) {
				t.Errorf("%s, read %d: %v, want %v", what, i, err, want)
			}
		}
	}
	raw := f.nexus.getCalls
	check("lead", read(jobLead, f.item.ID), nil)
	if r := f.nexus.delegated[0]; r.Viewer != jobLead || r.HiveProjectID != hiveA || r.Attempt != 1 || r.WorkItemID != f.item.ID || r.InstanceID != f.inst {
		t.Errorf("context = %+v", r)
	}
	check("peer", read(peer, f.item.ID), domain.ErrPermissionDenied)

	asked := len(f.nexus.delegated)
	check("another item", read(jobLead, "wi_other"), domain.ErrNotFound)
	if len(f.nexus.delegated) != asked {
		t.Error("Nexus was asked about a job of another item")
	}

	f.moveTo(t, "prj_b")
	check("lead of the new project", read(leadB, f.item.ID), domain.ErrPermissionDenied)
	check("lead of the first project", read(jobLead, f.item.ID), nil)

	f.nexus.jobs[id].Attempt = 2
	check("requeued", read(jobLead, f.item.ID), domain.ErrPermissionDenied)
	f.nexus.jobs[id].Attempt = 1

	f.nexus.mayRead = func(domain.JobViewer, string) bool { return false }
	check("lead no more", read(jobLead, f.item.ID), domain.ErrPermissionDenied)
	if f.nexus.getCalls != raw || len(f.nexus.opened) != 0 {
		t.Error("Flow read the job with its own access")
	}
}

// TestDelegatedRead_LegacyJob: a job from before projects were recorded has no
// details, and is not submitted again without one.
func TestDelegatedRead_LegacyJob(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	f.route(t)
	ctx := context.Background()
	if err := f.store.CreateNexusJob(ctx, &domain.NexusJob{JobID: "old", WorkItemID: f.item.ID, InstanceID: f.inst, Seq: 1,
		WaitStepID: stepDev, State: domain.NexusJobSubmitFailed, Spec: json.RawMessage(`{"id":"old"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.JobDetails(ctx, jobLead, f.item.ID, "old"); !errors.Is(err, domain.ErrPermissionDenied) || len(f.nexus.delegated) != 0 {
		t.Errorf("details: %v", err)
	}
	if _, _, _, _ = f.svc.SyncNexusJobs(ctx, f.item.ID); len(f.nexus.submitted) != 0 {
		t.Errorf("submitted = %v", f.nexus.submitted)
	}
}

// TestNexus_ItemShowsOnlyOutcome: nothing Nexus says about a job but its state
// reaches the item, its links, the audit log, chat or the answer of a sync.
func TestNexus_ItemShowsOnlyOutcome(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	ctx := context.Background()
	const id = "flow-wi_abc123-1"
	f.nexus.submitErr = errors.New("s3cret submit")
	f.move(t, "trn_start")
	_, _, _, err := f.svc.SyncNexusJobs(ctx, f.item.ID)
	f.nexus.submitErr = nil
	if _, _, _, err := f.svc.SyncNexusJobs(ctx, f.item.ID); err != nil {
		t.Fatal(err)
	}
	f.event(t, NexusEventArtifactsReady, id, "collecting", NexusEventData{Commit: strings.Repeat("c", 40),
		Artifacts: []domain.NexusArtifact{{Name: "s3cret.txt", Bytes: 1, SHA256: "s3cret"}}})
	f.event(t, NexusEventFinished, id, "failed", NexusEventData{Error: "s3cret", ErrorDetail: "s3cret", Links: map[string]string{"web": "https://nexus.example/s3cret"},
		SinkReceipt: &domain.NexusSinkReceipt{Type: "x", Ref: "s3cret", Digest: "s3cret"}})
	if j := f.job(t, id); j.Error == "" || j.WebURL == "" || j.SinkReceipt == nil {
		t.Fatalf("Flow's own record = %+v", j)
	}
	item := f.itemNow(t)
	links, lerr := f.store.ListExternalLinks(ctx, f.item.ID)
	events, aerr := f.store.ListAuditEventsByWorkflow(ctx, f.inst)
	if lerr != nil || aerr != nil || len(links) == 0 || len(events) == 0 || len(f.chat.all()) == 0 {
		t.Fatalf("links %v %v, events %v %v", links, lerr, events, aerr)
	}
	all, _ := json.Marshal([]any{item, links, events, f.chat.all(), f.job(t, id).Summary()})
	if strings.Contains(string(all), "s3cret") || err != nil && strings.Contains(err.Error(), "s3cret") {
		t.Errorf("shown: %s\n%v", all, err)
	}
	if fields := decodeFieldsMap(item.Fields); fields["nexus_job_state"] != "failed" || fields["nexus_job_id"] != id {
		t.Errorf("fields = %v", fields)
	}
}
