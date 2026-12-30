// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	jobTip     = "0123456789abcdef0123456789abcdef01234567"
	jobAttempt = "spa_1"
)

// newWorkerJobFixture is newNexusFixture with a worker "app-dev" whose attempt
// is jobAttempt, and feat/x pushed at jobTip.
func newWorkerJobFixture(t *testing.T) (*nexusFixture, *fakeComparer) {
	t.Helper()
	f := newNexusFixture(t, buildHook)
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, f.inst)
	if err != nil {
		t.Fatal(err)
	}
	for i := range inst.IntegrationConfigs {
		if inst.IntegrationConfigs[i].AdapterType == "runtime" {
			inst.IntegrationConfigs[i].Config = json.RawMessage(`{"worker_identity":["app-dev"],"job_profiles":[{"name":"app-test","large":"app-test-xl"},"app-web"]}`)
		}
	}
	inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{
		ID: "ic_cb", InstanceID: f.inst, AdapterType: "combine", Config: json.RawMessage(`{"repo":"app"}`)})
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if err := f.store.PutHoldAttempt(ctx, domain.HoldAttempt{TargetKind: domain.HoldTargetWorker, TargetID: "wkr_" + f.item.ID,
		SpawnAttemptID: jobAttempt, VMID: "vm_1", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	comb := &fakeComparer{tips: map[string]string{"app:feat/x": jobTip}}
	reg := domain.NewForgeRegistry()
	reg.Register(comb)
	f.svc.WithForges(reg)
	return f, comb
}

func (f *nexusFixture) jobRequest() WorkerJobRequest {
	return WorkerJobRequest{WorkItemID: f.item.ID, CallerIDs: []string{"app-dev"}, SpawnAttemptID: jobAttempt,
		Commit: jobTip, Commands: []string{"go vet ./...", "go test ./..."}}
}

// jobScript puts the script back together as a profile's step does.
func jobScript(t *testing.T, params map[string]any) string {
	t.Helper()
	var enc strings.Builder
	allowed := regexp.MustCompile(`^[A-Za-z0-9+/=]{0,200}$`)
	for i := 1; i <= len(params); i++ {
		v, _ := params[fmt.Sprintf("script%d", i)].(string)
		if !allowed.MatchString(v) || v == "" {
			t.Fatalf("script%d = %q", i, v)
		}
		enc.WriteString(v)
	}
	b, err := base64.StdEncoding.DecodeString(enc.String())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWorkerJob_Submits(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	req := f.jobRequest()
	req.Commit = strings.ToUpper(jobTip)
	req.Env = map[string]string{"GOFLAGS": "-race"}
	j, err := f.svc.RunWorkerJob(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if j.JobID != "flow-wi_abc123-1" || !j.WorkerRun || j.Commit != jobTip || j.State != "pending" || j.Profile != "app-test" {
		t.Fatalf("job = %+v", j)
	}
	doc := f.nexus.submitted[0]
	labels, _ := doc["labels"].(map[string]any)
	build, _ := doc["build"].(map[string]any)
	if doc["owner"] != "flow" || labels["flow.item"] != f.item.ID || labels["flow.instance"] != f.inst ||
		build["profile"] != "app-test" || build["repo"] != "app" || build["ref"] != jobTip {
		t.Fatalf("job document = %v", doc)
	}
	params, _ := build["params"].(map[string]any)
	if s := jobScript(t, params); !strings.Contains(s, "export GOFLAGS='-race'\n") || !strings.Contains(s, "\ngo vet ./...\n") {
		t.Fatalf("script = %s", s)
	}

	for want, change := range map[string]func(*WorkerJobRequest){
		"app-web":     func(r *WorkerJobRequest) { r.Profile = "app-web" },
		"app-test-xl": func(r *WorkerJobRequest) { r.Large = true },
	} {
		req := f.jobRequest()
		change(&req)
		if j, err := f.svc.RunWorkerJob(context.Background(), req); err != nil || j.Profile != want {
			t.Fatalf("job = %+v, %v", j, err)
		}
		last, _ := f.nexus.submitted[len(f.nexus.submitted)-1]["build"].(map[string]any)
		if last["profile"] != want {
			t.Errorf("profile = %v, want %s", last["profile"], want)
		}
	}
}

func TestWorkerJob_Refuses(t *testing.T) {
	f, comb := newWorkerJobFixture(t)
	for name, tc := range map[string]struct {
		change func(*WorkerJobRequest)
		want   error
		text   string
	}{
		"another agent":       {func(r *WorkerJobRequest) { r.CallerIDs = []string{"app-lead"} }, domain.ErrPermissionDenied, "own worker"},
		"nobody":              {func(r *WorkerJobRequest) { r.CallerIDs = nil }, domain.ErrPermissionDenied, "own worker"},
		"another worker":      {func(r *WorkerJobRequest) { r.SpawnAttemptID = "spa_2" }, domain.ErrPermissionDenied, "FLOW_SPAWN_ATTEMPT_ID"},
		"no attempt":          {func(r *WorkerJobRequest) { r.SpawnAttemptID = "" }, domain.ErrPermissionDenied, "FLOW_SPAWN_ATTEMPT_ID"},
		"local other item":    {func(r *WorkerJobRequest) { r.CallerIDs = []string{domain.LocalWorkerPrincipal("wi_other")} }, domain.ErrPermissionDenied, "own worker"},
		"unpushed commit":     {func(r *WorkerJobRequest) { r.Commit = strings.Repeat("a", 40) }, domain.ErrValidation, "push it first"},
		"unpushed branch":     {func(r *WorkerJobRequest) { r.Branch = "feat/y" }, domain.ErrValidation, "push it first"},
		"no commit":           {func(r *WorkerJobRequest) { r.Commit = "" }, domain.ErrValidation, "commit"},
		"unlisted profile":    {func(r *WorkerJobRequest) { r.Profile = "release" }, domain.ErrValidation, "app-test, app-web"},
		"large by name":       {func(r *WorkerJobRequest) { r.Profile = "app-test-xl" }, domain.ErrValidation, "not one of"},
		"no larger size":      {func(r *WorkerJobRequest) { r.Profile, r.Large = "app-web", true }, domain.ErrValidation, "no larger size"},
		"no commands":         {func(r *WorkerJobRequest) { r.Commands = nil }, domain.ErrValidation, "at least one"},
		"blank command":       {func(r *WorkerJobRequest) { r.Commands = []string{"true", " "} }, domain.ErrValidation, "command 2"},
		"bad variable":        {func(r *WorkerJobRequest) { r.Env = map[string]string{"A;rm": "x"} }, domain.ErrValidation, "variable name"},
		"too long a script":   {func(r *WorkerJobRequest) { r.Commands = []string{strings.Repeat("x", 2400)} }, domain.ErrValidation, "too long"},
		"unknown work item":   {func(r *WorkerJobRequest) { r.WorkItemID = "wi_none" }, domain.ErrNotFound, ""},
		"too many commands":   {func(r *WorkerJobRequest) { r.Commands = make([]string, 51) }, domain.ErrValidation, "at most 50"},
		"too long a key":      {func(r *WorkerJobRequest) { r.IdempotencyKey = strings.Repeat("k", 201) }, domain.ErrValidation, "idempotency_key"},
		"NUL in the variable": {func(r *WorkerJobRequest) { r.Env = map[string]string{"A": "x\x00"} }, domain.ErrValidation, "NUL"},
	} {
		req := f.jobRequest()
		tc.change(&req)
		if _, err := f.svc.RunWorkerJob(context.Background(), req); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s: %v", name, err)
		}
	}
	comb.err = errors.New("combine down")
	if _, err := f.svc.RunWorkerJob(context.Background(), f.jobRequest()); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("Combine down: %v", err)
	}
	if len(f.nexus.submitted) != 0 {
		t.Fatalf("submitted = %v", f.nexus.submitted)
	}
	if jobs, err := f.svc.ListWorkerJobs(context.Background(), f.item.ID); err != nil || len(jobs) != 0 {
		t.Fatalf("jobs = %v, %v", jobs, err)
	}
}

func TestWorkerJob_NexusRefuses(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	f.nexus.submitErr = fmt.Errorf("%w: unknown profile", domain.ErrValidation)
	if _, err := f.svc.RunWorkerJob(context.Background(), f.jobRequest()); !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "unknown profile") {
		t.Fatalf("err = %v", err)
	}
	if j := f.job(t, "flow-wi_abc123-1"); j.State != domain.NexusJobSubmitFailed || !j.Settled || !WorkerJobEnded(j) {
		t.Fatalf("job = %+v", j)
	}
}

// TestWorkerJob_IdempotencyKey: repeating a request never starts a second job.
func TestWorkerJob_IdempotencyKey(t *testing.T) {
	f, comb := newWorkerJobFixture(t)
	ctx := context.Background()
	req := f.jobRequest()
	req.IdempotencyKey = "key-1"

	// Nexus gives no answer at first; the repeat asks for the same job again.
	f.nexus.submitErr = errors.New("timeout")
	if _, err := f.svc.RunWorkerJob(ctx, req); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("first try: %v", err)
	}
	f.nexus.submitErr = nil
	first, err := f.svc.RunWorkerJob(ctx, req)
	if err != nil || first.JobID != "flow-wi_abc123-1" || first.State != "pending" || first.Error != "" || first.Settled {
		t.Fatalf("second try = %+v, %v", first, err)
	}

	// Nexus took the job, but Flow never heard so.
	if _, err := f.svc.updateNexusJob(ctx, first.JobID, func(j *domain.NexusJob) {
		j.State, j.Error, j.Settled = domain.NexusJobSubmitFailed, "timeout", true
	}); err != nil {
		t.Fatal(err)
	}
	if j, err := f.svc.RunWorkerJob(ctx, req); err != nil || j.JobID != first.JobID || WorkerJobEnded(j) {
		t.Fatalf("repeat of a job that Nexus has = %+v, %v", j, err)
	}

	// Also after the branch has moved on.
	comb.tips["app:feat/x"] = strings.Repeat("b", 40)
	if j, err := f.svc.RunWorkerJob(ctx, req); err != nil || j.JobID != first.JobID {
		t.Fatalf("repeat after a push = %+v, %v", j, err)
	}
	comb.tips["app:feat/x"] = jobTip

	other := req
	other.Commands = []string{"make"}
	if _, err := f.svc.RunWorkerJob(ctx, other); !errors.Is(err, domain.ErrAlreadyExists) || !strings.Contains(err.Error(), first.JobID) {
		t.Fatalf("another request with the key: %v", err)
	}
	stranger := req
	stranger.CallerIDs = []string{"app-lead"}
	if _, err := f.svc.RunWorkerJob(ctx, stranger); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("the key of another caller: %v", err)
	}
	if n := len(f.nexus.submitted); n != 1 {
		t.Fatalf("%d jobs submitted, want 1", n)
	}

	// Without a key, or with another one, each call is a job.
	for i, key := range []string{"", "", "key-2"} {
		r := f.jobRequest()
		r.IdempotencyKey = key
		if j, err := f.svc.RunWorkerJob(ctx, r); err != nil || j.JobID != fmt.Sprintf("flow-wi_abc123-%d", i+2) {
			t.Fatalf("key %q = %+v, %v", key, j, err)
		}
	}
}

// TestWorkerJob_ConcurrentRepeats: requests with one key at the same time make
// one job.
func TestWorkerJob_ConcurrentRepeats(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	req := f.jobRequest()
	req.IdempotencyKey = "key-1"
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() {
			j, err := f.svc.RunWorkerJob(context.Background(), req)
			if err == nil && j.JobID != "flow-wi_abc123-1" {
				err = fmt.Errorf("job %s", j.JobID)
			}
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if n := len(f.nexus.submitted); n != 1 {
		t.Errorf("%d jobs submitted, want 1", n)
	}
	if j := f.job(t, "flow-wi_abc123-1"); j.State != "pending" {
		t.Errorf("job = %+v", j)
	}
}

// TestWorkerJob_ScriptRuns runs the script as a profile's step would.
func TestWorkerJob_ScriptRuns(t *testing.T) {
	run := func(commands []string, env map[string]string) (string, error) {
		t.Helper()
		params, err := jobScriptParameters(commands, env)
		if err != nil {
			t.Fatal(err)
		}
		anyParams := map[string]any{}
		for k, v := range params {
			anyParams[k] = v
		}
		out, err := exec.Command("sh", "-c", jobScript(t, anyParams)).CombinedOutput()
		return string(out), err
	}
	out, err := run([]string{`echo "$A"`, "cd /", "pwd", `echo '%s'`}, map[string]string{"A": "it's $HOME `x`"})
	if err != nil || out != "+ echo \"$A\"\nit's $HOME `x`\n+ cd /\n+ pwd\n/\n+ echo '%s'\n%s\n" {
		t.Fatalf("out = %q, %v", out, err)
	}
	if out, err := run([]string{"exit 3", "echo no"}, nil); err == nil || strings.Contains(out, "\nno") {
		t.Fatalf("out = %q, %v", out, err)
	}
	if out, err := run([]string{"false", "echo no"}, nil); err == nil || strings.Contains(out, "\nno") {
		t.Fatalf("out = %q, %v", out, err)
	}
}

// TestWorkerJob_LeavesTheItemAlone: a worker's job never moves the item, even
// while a transition's job is waited for, and says nothing in chat.
func TestWorkerJob_LeavesTheItemAlone(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	ctx := context.Background()
	f.move(t, "trn_start")
	f.svc.waitNexus()
	f.chat.reset()
	before := f.itemNow(t)
	j, err := f.svc.RunWorkerJob(ctx, f.jobRequest())
	if err != nil {
		t.Fatal(err)
	}
	if j.JobID != "flow-wi_abc123-2" {
		t.Fatalf("job = %s", j.JobID)
	}
	f.nexus.finish(j.JobID, "failed", nil)
	f.event(t, NexusEventFinished, j.JobID, "failed", NexusEventData{})
	after := f.itemNow(t)
	if after.CurrentStepID != before.CurrentStepID || string(after.Fields) != string(before.Fields) || len(f.chat.all()) != 0 {
		t.Fatalf("item = %+v, notices = %v", after, f.chat.all())
	}
	if j := f.job(t, j.JobID); j.State != "failed" || !j.Settled {
		t.Fatalf("job = %+v", j)
	}
	// The transition's job goes on as before.
	f.nexus.finish("flow-wi_abc123-1", "done", []domain.NexusArtifact{})
	f.event(t, NexusEventFinished, "flow-wi_abc123-1", "done", NexusEventData{})
	if w := f.itemNow(t); w.CurrentStepID != stepOK {
		t.Fatalf("item is at %s", w.CurrentStepID)
	}
}

func TestWorkerJob_WaitLogAndArtifacts(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	f.route(t)
	ctx := context.Background()
	j, err := f.svc.RunWorkerJob(ctx, f.jobRequest())
	if err != nil {
		t.Fatal(err)
	}
	// Still running after the wait.
	if got, err := f.svc.GetWorkerJob(ctx, f.item.ID, j.JobID, 10*time.Millisecond); err != nil || WorkerJobEnded(got) {
		t.Fatalf("job = %+v, %v", got, err)
	}
	art := f.nexus.artifact(j.JobID, "out/report.txt", []byte("ok"))
	type result struct {
		job *domain.NexusJob
		err error
	}
	done := make(chan result, 1)
	go func() {
		got, err := f.svc.GetWorkerJob(ctx, f.item.ID, j.JobID, 30*time.Second)
		done <- result{got, err}
	}()
	time.Sleep(20 * time.Millisecond) // let it wait; the outcome is the same if it does not yet
	f.nexus.finish(j.JobID, "done", []domain.NexusArtifact{art})
	f.event(t, NexusEventFinished, j.JobID, "done", NexusEventData{})
	select {
	case r := <-done:
		if r.err != nil || r.job.State != "done" || len(r.job.Artifacts) != 1 {
			t.Fatalf("job = %+v, %v", r.job, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the event did not wake the waiting request")
	}

	if l, err := f.svc.JobLog(ctx, jobLead, f.item.ID, j.JobID, "", 5); err != nil || l.Text != j.JobID+" last 5" {
		t.Fatalf("log = %+v, %v", l, err)
	}
	if _, err := f.svc.JobLog(ctx, jobLead, f.item.ID, j.JobID, "../x", 5); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("log of step ../x: %v", err)
	}
	if l, err := f.svc.JobArtifactLink(ctx, jobLead, f.item.ID, j.JobID, "out/report.txt"); err != nil || l.SHA256 != art.SHA256 {
		t.Fatalf("link = %+v, %v", l, err)
	}
	if _, err := f.svc.JobArtifactLink(ctx, jobLead, f.item.ID, j.JobID, "nope"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("unknown artifact: %v", err)
	}
	// Another item's name gives no access.
	if _, err := f.svc.GetWorkerJob(ctx, "wi_other", j.JobID, 0); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("job of another item: %v", err)
	}
	f.move(t, "trn_start")
	if _, err := f.svc.GetWorkerJob(ctx, f.item.ID, "flow-wi_abc123-2", 0); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a transition's job as a worker's: %v", err)
	}
}

func (f *nexusFixture) cancelRequest(jobID string) CancelWorkerJobRequest {
	return CancelWorkerJobRequest{WorkItemID: f.item.ID, JobID: jobID, CallerIDs: []string{"app-dev"}, SpawnAttemptID: jobAttempt}
}

func (f *nexusFixture) setAttempt(t *testing.T, attempt string) {
	t.Helper()
	if err := f.store.PutHoldAttempt(context.Background(), domain.HoldAttempt{TargetKind: domain.HoldTargetWorker, TargetID: "wkr_" + f.item.ID,
		SpawnAttemptID: attempt, VMID: "vm_1", UpdatedAt: time.Now().Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
}

func TestCancelWorkerJob(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	ctx := context.Background()
	run := func() string {
		t.Helper()
		j, err := f.svc.RunWorkerJob(ctx, f.jobRequest())
		if err != nil {
			t.Fatal(err)
		}
		return j.JobID
	}

	// A pending job is cancelled at once, and cancelling it again changes nothing.
	pending := run()
	for range 2 {
		if j, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(pending)); err != nil || j.State != domain.NexusJobCancelled || !j.Settled {
			t.Fatalf("pending job = %+v, %v", j, err)
		}
	}
	if len(f.nexus.cancels) != 1 || !f.audited(t, domain.AuditEventNexusJobCancelRequested) {
		t.Fatalf("cancels = %v, or not audited", f.nexus.cancels)
	}

	// A running one runs until Nexus has stopped it.
	running := run()
	f.nexus.jobs[running].State = "running"
	if j, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(running)); err != nil || j.State != "running" || j.Settled {
		t.Fatalf("running job = %+v, %v", j, err)
	}
	f.nexus.jobs[running].State = domain.NexusJobCancelled
	if j, err := f.svc.GetWorkerJob(ctx, f.item.ID, running, 0); err != nil || j.State != domain.NexusJobCancelled || !j.Settled {
		t.Fatalf("after it stopped = %+v, %v", j, err)
	}

	// Flow has not heard yet that this one is done.
	done := run()
	f.nexus.jobs[done].State = domain.NexusJobDone
	if j, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(done)); err != nil || j.State != domain.NexusJobDone {
		t.Fatalf("finished job = %+v, %v", j, err)
	}

	// Nexus's refusal of Flow's key is not one of the caller, and its words stay
	// in Flow's log.
	kept := run()
	f.nexus.cancelErr = fmt.Errorf("%w: s3cret", domain.ErrPermissionDenied)
	if _, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(kept)); !errors.Is(err, domain.ErrRuntimeUnavailable) ||
		errors.Is(err, domain.ErrPermissionDenied) || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("Nexus refuses: %v", err)
	}
	f.nexus.cancelErr = fmt.Errorf("%w: other conflict", domain.ErrAlreadyExists)
	if _, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(kept)); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("conflict on a job that has not ended: %v", err)
	}
	if j := f.job(t, kept); j.State != "pending" {
		t.Fatalf("job = %+v", j)
	}
}

// TestCancelWorkerJob_NotConfirmed: Flow does not know whether Nexus has the job.
func TestCancelWorkerJob_NotConfirmed(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	ctx := context.Background()
	f.nexus.submitErr = errors.New("timeout")
	if _, err := f.svc.RunWorkerJob(ctx, f.jobRequest()); err == nil {
		t.Fatal("submitted")
	}
	const id = "flow-wi_abc123-1"
	if j, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(id)); err != nil || j.State != domain.NexusJobSubmitFailed {
		t.Fatalf("Nexus lacks it: %+v, %v", j, err)
	}
	f.nexus.jobs[id] = &domain.NexusJobStatus{ID: id, State: "pending", Attempt: 1}
	if j, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(id)); err != nil || j.State != domain.NexusJobCancelled || !j.Settled {
		t.Fatalf("Nexus has it: %+v, %v", j, err)
	}

	j := f.job(t, id)
	j.JobID, j.Seq, j.State, j.Settled = "flow-wi_abc123-2", 2, domain.NexusJobSubmitting, false
	if err := f.store.CreateNexusJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(j.JobID)); !errors.Is(err, domain.ErrInvalidState) || !strings.Contains(err.Error(), "try again") {
		t.Fatalf("being submitted: %v", err)
	}
}

func TestCancelWorkerJob_Refuses(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	ctx := context.Background()
	job, err := f.svc.RunWorkerJob(ctx, f.jobRequest())
	if err != nil {
		t.Fatal(err)
	}
	other := *f.item
	other.ID = "wi_other"
	if err := f.store.CreateWorkItem(ctx, &other); err != nil {
		t.Fatal(err)
	}
	if err := f.store.PutHoldAttempt(ctx, domain.HoldAttempt{TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_other",
		SpawnAttemptID: "spa_other", VMID: "vm_2", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	add := func(id string, seq int, workerRun bool, attempt string) {
		t.Helper()
		j := *job
		j.JobID, j.Seq, j.WorkerRun, j.SpawnAttemptID = id, seq, workerRun, attempt
		if err := f.store.CreateNexusJob(ctx, &j); err != nil {
			t.Fatal(err)
		}
	}
	add("job-of-hook", 7, false, "")
	add("job-from-before", 8, true, "")

	local := []string{domain.LocalWorkerPrincipal(f.item.ID)}
	for name, tc := range map[string]struct {
		change func(*CancelWorkerJobRequest)
		want   error
		text   string
	}{
		"another agent":        {func(r *CancelWorkerJobRequest) { r.CallerIDs = []string{"app-lead"} }, domain.ErrPermissionDenied, "own worker"},
		"nobody":               {func(r *CancelWorkerJobRequest) { r.CallerIDs = nil }, domain.ErrPermissionDenied, "own worker"},
		"another attempt":      {func(r *CancelWorkerJobRequest) { r.SpawnAttemptID = "spa_2" }, domain.ErrPermissionDenied, "FLOW_SPAWN_ATTEMPT_ID"},
		"no attempt":           {func(r *CancelWorkerJobRequest) { r.SpawnAttemptID = "" }, domain.ErrPermissionDenied, "FLOW_SPAWN_ATTEMPT_ID"},
		"local, old attempt":   {func(r *CancelWorkerJobRequest) { r.CallerIDs, r.SpawnAttemptID = local, "spa_0" }, domain.ErrPermissionDenied, "FLOW_SPAWN_ATTEMPT_ID"},
		"local, other item":    {func(r *CancelWorkerJobRequest) { r.CallerIDs = []string{domain.LocalWorkerPrincipal("wi_other")} }, domain.ErrPermissionDenied, "own worker"},
		"other item's path":    {func(r *CancelWorkerJobRequest) { r.WorkItemID, r.SpawnAttemptID = "wi_other", "spa_other" }, domain.ErrNotFound, "no worker job"},
		"other item's worker":  {func(r *CancelWorkerJobRequest) { r.SpawnAttemptID = "spa_other" }, domain.ErrPermissionDenied, "FLOW_SPAWN_ATTEMPT_ID"},
		"unknown job":          {func(r *CancelWorkerJobRequest) { r.JobID = "flow-wi_abc123-9" }, domain.ErrNotFound, ""},
		"unknown item":         {func(r *CancelWorkerJobRequest) { r.WorkItemID = "wi_none" }, domain.ErrNotFound, ""},
		"a transition's job":   {func(r *CancelWorkerJobRequest) { r.JobID = "job-of-hook" }, domain.ErrNotFound, "no worker job"},
		"no attempt on record": {func(r *CancelWorkerJobRequest) { r.JobID = "job-from-before" }, domain.ErrPermissionDenied, "not started by this attempt"},
	} {
		req := f.cancelRequest(job.JobID)
		tc.change(&req)
		if _, err := f.svc.CancelWorkerJob(ctx, req); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// The next attempt is the current worker, but the job is not its own; the
	// old attempt is no longer the current worker.
	f.setAttempt(t, "spa_2")
	next := f.cancelRequest(job.JobID)
	next.SpawnAttemptID = "spa_2"
	if _, err := f.svc.CancelWorkerJob(ctx, next); !errors.Is(err, domain.ErrPermissionDenied) || !strings.Contains(err.Error(), "not started by this attempt") {
		t.Errorf("next attempt: %v", err)
	}
	if _, err := f.svc.CancelWorkerJob(ctx, f.cancelRequest(job.JobID)); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("old attempt: %v", err)
	}
	if len(f.nexus.cancels) != 0 {
		t.Fatalf("Nexus was asked to cancel %v", f.nexus.cancels)
	}

	// The local worker's own current attempt may.
	f.setAttempt(t, jobAttempt)
	req := f.cancelRequest(job.JobID)
	req.CallerIDs = local
	if j, err := f.svc.CancelWorkerJob(ctx, req); err != nil || j.State != domain.NexusJobCancelled {
		t.Fatalf("local worker = %+v, %v", j, err)
	}
}
