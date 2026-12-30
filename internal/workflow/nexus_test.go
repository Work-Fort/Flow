// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// fakeNexus is an in-memory Nexus job API.
type fakeNexus struct {
	mu        sync.Mutex
	submitted []map[string]any
	jobs      map[string]*domain.NexusJobStatus
	files     map[string][]byte // artifact content by "job/name"
	submitErr error
	// busy makes that many job submits answer 409 without taking the job,
	// as Nexus does when the job's remote device is leased.
	busy    int
	replays []string
	// replayErr is what ReplayWebhook answers per subscription.
	replayErr map[string]error
	getCalls  int
	opened    []string // artifact names OpenArtifact was called for
	// leases are the remote device leases by job; leasesErr fails their read.
	leases    map[string][]domain.RemoteDeviceLease
	leasesErr error
	// mayRead stands for Nexus's own check of a viewer and a Hive project;
	// delegated are the calls it got.
	mayRead   func(v domain.JobViewer, project string) bool
	delegated []domain.DelegatedJobRead
	// dropProject makes submits ignore hive_project_id.
	dropProject bool
	// cancels are the jobs that CancelJob was called for; cancelErr fails it.
	cancels   []string
	cancelErr error
}

// CancelJob cancels a pending job at once and leaves a running one running, as
// Nexus does until it has stopped it.
func (f *fakeNexus) CancelJob(_ context.Context, id string) (*domain.NexusJobStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, id)
	st, ok := f.jobs[id]
	switch {
	case f.cancelErr != nil:
		return nil, f.cancelErr
	case !ok:
		return nil, domain.ErrNotFound
	case domain.NexusJobTerminal(st.State):
		return nil, fmt.Errorf("%w: the job is already finished", domain.ErrAlreadyExists)
	case st.State == "pending":
		st.State, st.Error = domain.NexusJobCancelled, "cancelled"
	}
	c := *st
	return &c, nil
}

// delegatedJob checks a delegated read as Nexus does.
func (f *fakeNexus) delegatedJob(r domain.DelegatedJobRead) (*domain.NexusJobStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delegated = append(f.delegated, r)
	st, ok := f.jobs[r.JobID]
	if !ok || st.HiveProjectID != r.HiveProjectID || st.Attempt != r.Attempt || f.mayRead == nil || !f.mayRead(r.Viewer, st.HiveProjectID) {
		return nil, domain.ErrPermissionDenied
	}
	return st, nil
}

func (f *fakeNexus) ReadJobFor(_ context.Context, r domain.DelegatedJobRead) (json.RawMessage, error) {
	st, err := f.delegatedJob(r)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(fmt.Sprintf(`{"id":%q,"state":%q}`, st.ID, st.State)), nil
}

func (f *fakeNexus) StepLogFor(_ context.Context, r domain.DelegatedJobRead, step string, tail int) (*domain.NexusStepLog, error) {
	if _, err := f.delegatedJob(r); err != nil {
		return nil, err
	}
	return &domain.NexusStepLog{Text: fmt.Sprintf("%s %s %d", r.JobID, step, tail)}, nil
}

func (f *fakeNexus) ArtifactLinkFor(_ context.Context, r domain.DelegatedJobRead, name string) (*domain.NexusArtifactLink, error) {
	st, err := f.delegatedJob(r)
	if err != nil {
		return nil, err
	}
	for _, a := range st.Artifacts {
		if a.Name == name {
			return &domain.NexusArtifactLink{Name: name, SHA256: a.SHA256, Bytes: a.Bytes, URL: "https://storage.example/" + name + "?sig=s3cret", ExpiresAt: time.Now().Add(time.Minute)}, nil
		}
	}
	return nil, domain.ErrPermissionDenied
}

func newFakeNexus() *fakeNexus {
	return &fakeNexus{jobs: map[string]*domain.NexusJobStatus{}, files: map[string][]byte{}}
}

func (f *fakeNexus) SubmitJob(_ context.Context, spec json.RawMessage) (*domain.NexusJobStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submitErr != nil {
		return nil, f.submitErr
	}
	if f.busy > 0 {
		f.busy--
		return nil, fmt.Errorf("%w: device leased", domain.ErrAlreadyExists)
	}
	var doc map[string]any
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, err
	}
	id, _ := doc["id"].(string)
	if _, ok := f.jobs[id]; ok {
		return nil, fmt.Errorf("%w: job exists", domain.ErrAlreadyExists)
	}
	f.submitted = append(f.submitted, doc)
	_, build := doc["build"]
	f.jobs[id] = &domain.NexusJobStatus{ID: id, State: "pending", Build: build, Attempt: 1}
	if !f.dropProject {
		f.jobs[id].HiveProjectID, _ = doc["hive_project_id"].(string)
	}
	return f.jobs[id], nil
}

// WebBaseURL is the Nexus URL relative job links resolve against.
func (f *fakeNexus) WebBaseURL() string { return "https://nexus.example:7070" }

func (f *fakeNexus) GetJob(_ context.Context, id string) (*domain.NexusJobStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getCalls++
	st, ok := f.jobs[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	c := *st
	return &c, nil
}

func (f *fakeNexus) JobRemoteDevices(_ context.Context, id string) ([]domain.RemoteDeviceLease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leases[id], f.leasesErr
}

func (f *fakeNexus) OpenArtifact(_ context.Context, id, name string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, name)
	b, ok := f.files[id+"/"+name]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (f *fakeNexus) ReplayWebhook(_ context.Context, sub, after string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replays = append(f.replays, sub+"@"+after)
	if err := f.replayErr[sub]; err != nil {
		return 0, err
	}
	return 3, nil
}

func (f *fakeNexus) finish(id, state string, arts []domain.NexusArtifact) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.jobs[id]
	st.State = state
	if arts != nil {
		st.Artifacts, st.ArtifactsCollected = arts, true
	}
}

// artifact stores content for a job and returns its record.
func (f *fakeNexus) artifact(job, name string, content []byte) domain.NexusArtifact {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[job+"/"+name] = content
	sum := sha256.Sum256(content)
	return domain.NexusArtifact{Name: name, Bytes: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}
}

// fakeChat records notices and uploads.
type fakeChat struct {
	mu        sync.Mutex
	notices   []domain.ChatNotice
	uploads   map[string][]byte
	types     map[string]string // content type by uploaded filename
	maxUpload int64
	failPosts int
	// onUpload, when set, runs at the start of each upload.
	onUpload func()
}

func (c *fakeChat) PostMessage(context.Context, string, string, json.RawMessage) (int64, error) {
	return 0, nil
}
func (c *fakeChat) CreateChannel(context.Context, string, bool) error { return nil }
func (c *fakeChat) JoinChannel(context.Context, string) error         { return nil }
func (c *fakeChat) PostNotice(_ context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failPosts > 0 {
		c.failPosts--
		return nil, errors.New("chat unavailable")
	}
	for _, old := range c.notices {
		if n.IdempotencyKey != "" && old.IdempotencyKey == n.IdempotencyKey {
			return &domain.ChatNoticeResult{}, nil
		}
	}
	c.notices = append(c.notices, n)
	return &domain.ChatNoticeResult{MessageID: int64(len(c.notices))}, nil
}
func (c *fakeChat) MediaConfig(context.Context) (*domain.ChatMediaConfig, error) {
	return &domain.ChatMediaConfig{Enabled: true, MaxUploadBytes: c.maxUpload, MaxAttachments: 10}, nil
}
func (c *fakeChat) UploadAttachment(ctx context.Context, _, filename, contentType string, r io.Reader, size int64) (string, error) {
	if c.onUpload != nil {
		c.onUpload()
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("upload: %w", err)
	}
	b, err := io.ReadAll(r)
	if err != nil || int64(len(b)) != size {
		return "", fmt.Errorf("upload: read %d of %d bytes: %v", len(b), size, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.uploads == nil {
		c.uploads = map[string][]byte{}
	}
	id := fmt.Sprintf("att_%d_%s", len(c.uploads)+1, filename)
	c.uploads[id] = b
	if c.types == nil {
		c.types = map[string]string{}
	}
	c.types[filename] = contentType
	return id, nil
}

// reset forgets the notices posted so far.
func (c *fakeChat) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notices = nil
}

func (c *fakeChat) all() []domain.ChatNotice {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.notices)
}

type nexusFixture struct {
	svc   *Service
	store domain.Store
	nexus *fakeNexus
	chat  *fakeChat
	inst  string
	item  *domain.WorkItem
}

const (
	stepDev   = "stp_dev"
	stepBuild = "stp_build"
	stepOK    = "stp_ok"
	stepBad   = "stp_bad"
)

// newNexusFixture seeds dev --start_build[nexus hook]--> build
// --build_ok--> ok, build --build_failed--> bad, and an item at dev.
func newNexusFixture(t *testing.T, hookCfg string) *nexusFixture {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	tmpl := &domain.WorkflowTemplate{
		ID: "tpl_nx", Name: "nx", Version: 1,
		Steps: []domain.Step{
			{ID: stepDev, TemplateID: "tpl_nx", Key: "dev", Name: "Dev", Type: domain.StepTypeTask},
			{ID: stepBuild, TemplateID: "tpl_nx", Key: "build", Name: "Build", Type: domain.StepTypeTask, Position: 1},
			{ID: stepOK, TemplateID: "tpl_nx", Key: "ok", Name: "OK", Type: domain.StepTypeTask, Position: 2},
			{ID: stepBad, TemplateID: "tpl_nx", Key: "bad", Name: "Bad", Type: domain.StepTypeTask, Position: 3},
		},
		Transitions: []domain.Transition{
			{ID: "trn_start", TemplateID: "tpl_nx", Key: "start_build", Name: "Start", FromStepID: stepDev, ToStepID: stepBuild},
			{ID: "trn_ok", TemplateID: "tpl_nx", Key: "build_ok", Name: "OK", FromStepID: stepBuild, ToStepID: stepOK},
			{ID: "trn_bad", TemplateID: "tpl_nx", Key: "build_failed", Name: "Bad", FromStepID: stepBuild, ToStepID: stepBad},
			{ID: "trn_back", TemplateID: "tpl_nx", Key: "back", Name: "Back", FromStepID: stepBuild, ToStepID: stepDev},
		},
		IntegrationHooks: []domain.IntegrationHook{
			{ID: "hk_nx", TemplateID: "tpl_nx", TransitionID: "trn_start", Event: "transition", AdapterType: "nexus", Action: "submit_job", Config: json.RawMessage(hookCfg)},
		},
	}
	if err := store.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	inst := &domain.WorkflowInstance{
		ID: "ins_nx", TemplateID: "tpl_nx", TemplateVersion: 1, TeamID: "t", Name: "nx", Status: domain.InstanceStatusActive,
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_nx", InstanceID: "ins_nx", AdapterType: "nexus", Config: json.RawMessage(`{"owner":"flow","job":{"priority":5}}`)},
			{ID: "ic_rt", InstanceID: "ins_nx", AdapterType: "runtime", Config: json.RawMessage(`{"notify_mentions":["app-lead"]}`)},
		},
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	item := &domain.WorkItem{ID: "wi_abc123", InstanceID: "ins_nx", Title: "Build it", CurrentStepID: stepDev,
		Priority: domain.PriorityNormal, Fields: json.RawMessage(`{"notify_channel":"app","combine_branch":"feat/x"}`)}
	if err := store.CreateWorkItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	nx, chat := newFakeNexus(), &fakeChat{maxUpload: 1024}
	svc := New(store, nil, evaluators.New()).WithChat(chat).WithNexus(nx, "wh_flow")
	svc.nexus.retryDelays = nil
	return &nexusFixture{svc: svc, store: store, nexus: nx, chat: chat, inst: "ins_nx", item: item}
}

const buildHook = `{"job":{"build":{"profile":"go","repo":"app","ref":"{{field.combine_branch}}"},"labels":{"team":"x"}},
	"on_success":"build_ok","on_failure":"build_failed"}`

// attachHook is buildHook with a policy that attaches the default types.
var attachHook = strings.Replace(buildHook, `"on_success"`, `"artifacts":{"include_defaults":true},"on_success"`, 1)

func (f *nexusFixture) move(t *testing.T, transition string) {
	t.Helper()
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: f.item.ID, TransitionID: transition, ActorAgentID: "dev"}); err != nil {
		t.Fatalf("transition %s: %v", transition, err)
	}
}

func (f *nexusFixture) event(t *testing.T, typ, job, state string, data NexusEventData) {
	t.Helper()
	data.JobID, data.State = job, state
	if err := f.svc.HandleNexusEvent(context.Background(), NexusEvent{WebhookID: "msg_flow_1", Type: typ, Data: data}); err != nil {
		t.Fatalf("event %s: %v", typ, err)
	}
	f.svc.waitNexus()
}

func (f *nexusFixture) itemNow(t *testing.T) *domain.WorkItem {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), f.item.ID)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (f *nexusFixture) job(t *testing.T, id string) *domain.NexusJob {
	t.Helper()
	j, err := f.store.GetNexusJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestNexus_SubmitsJobOnTransition(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.move(t, "trn_start")
	if len(f.nexus.submitted) != 1 {
		t.Fatalf("submitted = %v", f.nexus.submitted)
	}
	doc := f.nexus.submitted[0]
	labels, _ := doc["labels"].(map[string]any)
	build, _ := doc["build"].(map[string]any)
	if doc["id"] != "flow-wi_abc123-1" || doc["owner"] != "flow" || doc["priority"] != float64(5) ||
		labels["flow.item"] != "wi_abc123" || labels["flow.instance"] != "ins_nx" || labels["team"] != "x" ||
		build["ref"] != "feat/x" {
		t.Fatalf("job document = %v", doc)
	}
	j := f.job(t, "flow-wi_abc123-1")
	if j.WaitStepID != stepBuild || j.State != "pending" || !j.Build || j.OnSuccess != "build_ok" {
		t.Fatalf("job = %+v", j)
	}
	if fields := decodeFieldsMap(f.itemNow(t).Fields); fields["nexus_job_id"] != "flow-wi_abc123-1" || fields["nexus_job_state"] != "pending" {
		t.Fatalf("item fields = %v", fields)
	}

	// A second round gets the next number.
	f.move(t, "trn_back")
	f.move(t, "trn_start")
	if len(f.nexus.submitted) != 2 || f.nexus.submitted[1]["id"] != "flow-wi_abc123-2" {
		t.Fatalf("second job = %v", f.nexus.submitted)
	}
}

func TestNexus_BuildDoneCopiesArtifactsAndMovesOn(t *testing.T) {
	f := newNexusFixture(t, attachHook)
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	f.event(t, NexusEventStarted, job, "running", NexusEventData{})
	if got := f.job(t, job).State; got != "running" {
		t.Fatalf("state after started = %s", got)
	}
	text := f.nexus.artifact(job, "out/report.txt", []byte("all tests passed\n"))
	bin := f.nexus.artifact(job, "bin/tool", append([]byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}, make([]byte, 64)...))
	big := f.nexus.artifact(job, "big.log", bytes.Repeat([]byte("x"), 2048))
	arts := []domain.NexusArtifact{text, bin, big}
	data := NexusEventData{Artifacts: arts, Links: map[string]string{"web": "https://nexus.example/#/job/" + job}}
	f.event(t, NexusEventArtifactsReady, job, "collecting", data)

	notices := f.chat.all()
	if len(notices) != 1 {
		t.Fatalf("notices after artifacts_ready = %+v", notices)
	}
	n := notices[0]
	if n.Channel != "app" || len(n.AttachmentIDs) != 1 || len(n.Mentions) != 0 ||
		!strings.Contains(n.Content, "- `out/report.txt` (attached)\n") ||
		!strings.Contains(n.Content, "2 not attached") || !strings.Contains(n.Content, "`flow jobs artifacts "+job+" --item wi_abc123 -o DIR`") ||
		strings.Contains(n.Content, "bin/tool") || strings.Contains(n.Content, "big.log") || strings.Contains(n.Content, "https://") {
		t.Fatalf("artifacts notice = %+v", n)
	}
	if got := f.chat.uploads[n.AttachmentIDs[0]]; string(got) != "all tests passed\n" {
		t.Fatalf("uploaded = %q", got)
	}

	f.event(t, NexusEventFinished, job, "done", NexusEventData{})
	f.event(t, NexusEventFinished, job, "done", NexusEventData{}) // at least once
	notices = f.chat.all()
	if len(notices) != 2 || !strings.HasPrefix(notices[1].Content, "@app-lead ✅ Nexus job "+job) || !slices.Equal(notices[1].Mentions, []string{"app-lead"}) {
		t.Fatalf("notices after finished = %+v", notices)
	}
	if w := f.itemNow(t); w.CurrentStepID != stepOK {
		t.Fatalf("item at %s, want %s", w.CurrentStepID, stepOK)
	}
	j := f.job(t, job)
	if !j.Settled || !j.Transitioned || len(j.Artifacts) != 3 {
		t.Fatalf("job = %+v", j)
	}
	fields := decodeFieldsMap(f.itemNow(t).Fields)
	if fields["nexus_job_state"] != "done" || fields["nexus_job_url"] != nil || fields["nexus_artifacts"] != nil {
		t.Fatalf("fields = %v", fields)
	}
}

func TestNexusWebURL(t *testing.T) {
	const base = "https://nexus.example:7070"
	for _, tc := range []struct{ web, base, want string }{
		{"https://public.example/#/job/j1", base, "https://public.example/#/job/j1"},
		{"http://public.example/#/job/j1", "", "http://public.example/#/job/j1"},
		{"/#/job/j1", base, "https://nexus.example:7070/#/job/j1"},
		{"/#/job/j1", base + "/", "https://nexus.example:7070/#/job/j1"},
		{"/#/job/j1", "", ""},
		{"", base, ""},
		{"javascript:alert(1)", base, ""},
	} {
		if got := nexusWebURL(map[string]string{"web": tc.web}, tc.base); got != tc.want {
			t.Errorf("nexusWebURL(%q, %q) = %q, want %q", tc.web, tc.base, got, tc.want)
		}
	}
}

func TestNexus_RelativeJobLinkResolvesAgainstNexusURL(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	f.event(t, NexusEventStarted, job, "running", NexusEventData{Links: map[string]string{"web": "/#/job/" + job}})
	want := "https://nexus.example:7070/#/job/" + job
	if got := f.job(t, job).WebURL; got != want {
		t.Fatalf("job web URL = %q, want %q", got, want)
	}
}

func TestNexus_FailedJobTakesFailureTransition(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.move(t, "trn_start")
	f.event(t, NexusEventFinished, "flow-wi_abc123-1", "failed", NexusEventData{Error: "step_failed", ErrorDetail: "02-compile exited 2"})
	if w := f.itemNow(t); w.CurrentStepID != stepBad {
		t.Fatalf("item at %s, want %s", w.CurrentStepID, stepBad)
	}
	notices := f.chat.all()
	if len(notices) != 1 || !strings.Contains(notices[0].Content, "failed.") || strings.Contains(notices[0].Content, "step_failed") {
		t.Fatalf("notices = %+v", notices)
	}
	if f.nexus.getCalls != 0 {
		t.Fatalf("a failed job's artifacts were read")
	}
	// A late started event does not bring the job back.
	f.event(t, NexusEventStarted, "flow-wi_abc123-1", "running", NexusEventData{})
	if j := f.job(t, "flow-wi_abc123-1"); j.State != "failed" || j.Error != "step_failed: 02-compile exited 2" {
		t.Fatalf("job = %+v", j)
	}
}

func TestNexus_FinishedBeforeArtifactsReadyReadsTheJob(t *testing.T) {
	f := newNexusFixture(t, attachHook)
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	a := f.nexus.artifact(job, "notes.md", []byte("# notes\n"))
	f.nexus.finish(job, "done", []domain.NexusArtifact{a})
	f.event(t, NexusEventFinished, job, "done", NexusEventData{})
	notices := f.chat.all()
	if len(notices) != 2 || len(notices[0].AttachmentIDs) != 1 || !strings.HasPrefix(notices[1].Content, "@app-lead ✅") {
		t.Fatalf("notices = %+v", notices)
	}
	// The late artifacts_ready changes nothing.
	f.event(t, NexusEventArtifactsReady, job, "collecting", NexusEventData{Artifacts: []domain.NexusArtifact{a}})
	if got := len(f.chat.all()); got != 2 {
		t.Fatalf("notices after late artifacts_ready = %d", got)
	}
}

func TestNexus_ChecksumMismatchIsAReference(t *testing.T) {
	f := newNexusFixture(t, attachHook)
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	a := f.nexus.artifact(job, "a.txt", []byte("hello"))
	a.SHA256 = strings.Repeat("0", 64)
	f.event(t, NexusEventArtifactsReady, job, "collecting", NexusEventData{Artifacts: []domain.NexusArtifact{a}})
	n := f.chat.all()
	if len(n) != 1 || len(n[0].AttachmentIDs) != 0 || !strings.Contains(n[0].Content, "1 not attached") {
		t.Fatalf("notices = %+v", n)
	}
}

func TestNexus_ItemMovedOnIsNotMoved(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.move(t, "trn_start")
	f.move(t, "trn_back")
	f.event(t, NexusEventFinished, "flow-wi_abc123-1", "done", NexusEventData{})
	f.nexus.finish("flow-wi_abc123-1", "done", []domain.NexusArtifact{})
	f.svc.waitNexus()
	if w := f.itemNow(t); w.CurrentStepID != stepDev {
		t.Fatalf("item at %s, want %s", w.CurrentStepID, stepDev)
	}
	f.assertNoSideEffects(t)
	j := f.job(t, "flow-wi_abc123-1")
	if !j.Settled || j.ArtifactsPosted || j.ResultPosted || j.Transitioned {
		t.Fatalf("job = %+v", j)
	}
	if !f.audited(t, domain.AuditEventNexusTransitionSkipped) {
		t.Fatal("no skip audited")
	}
}

// assertNoSideEffects fails if anything went to chat or an artifact was read.
func (f *nexusFixture) assertNoSideEffects(t *testing.T) {
	t.Helper()
	if n := f.chat.all(); len(n) != 0 {
		t.Fatalf("chat notices = %+v", n)
	}
	f.chat.mu.Lock()
	uploads := len(f.chat.uploads)
	f.chat.mu.Unlock()
	f.nexus.mu.Lock()
	opened := len(f.nexus.opened)
	f.nexus.mu.Unlock()
	if uploads != 0 || opened != 0 {
		t.Fatalf("uploads = %d, artifacts opened = %d", uploads, opened)
	}
}

func (f *nexusFixture) audited(t *testing.T, ty domain.AuditEventType) bool {
	t.Helper()
	events, err := f.store.ListAuditEventsByWorkflow(context.Background(), f.inst)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(events, func(e *domain.AuditEvent) bool { return e.Type == ty })
}

// wi_17306f4cf5a2: an unsettled ended job whose item was closed elsewhere
// is settled at start without copying its artifacts or posting.
func TestNexus_StartSkipsStaleUnsettledJobAfterItemLeftWaitStep(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	ctx := context.Background()
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	a := f.nexus.artifact(job, "app.apk", bytes.Repeat([]byte("x"), 512))
	f.nexus.finish(job, "done", []domain.NexusArtifact{a})
	// The end was stored but not handled, and the item was failed by hand.
	if _, err := f.svc.updateNexusJob(ctx, job, func(j *domain.NexusJob) { j.State = "done" }); err != nil {
		t.Fatal(err)
	}
	f.move(t, "trn_bad")
	before := f.itemNow(t)
	f.nexus.mu.Lock()
	gets := f.nexus.getCalls
	f.nexus.mu.Unlock()

	f.svc.StartNexus(ctx)
	f.svc.waitNexus()

	f.assertNoSideEffects(t)
	if f.nexus.getCalls != gets {
		t.Fatalf("job read for artifacts: %d calls", f.nexus.getCalls-gets)
	}
	after := f.itemNow(t)
	if after.CurrentStepID != stepBad || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("item changed: step %s updated %v -> %v", after.CurrentStepID, before.UpdatedAt, after.UpdatedAt)
	}
	if j := f.job(t, job); !j.Settled || j.ArtifactsPosted || j.ResultPosted || j.Transitioned {
		t.Fatalf("job = %+v", j)
	}
	if !f.audited(t, domain.AuditEventNexusJobFinished) || !f.audited(t, domain.AuditEventNexusTransitionSkipped) {
		t.Fatal("skip not audited")
	}
}

func TestNexus_SupersededRunningJobDoesNotPostOrTransition(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.move(t, "trn_start")
	const old, latest = "flow-wi_abc123-1", "flow-wi_abc123-2"
	f.event(t, NexusEventStarted, old, "running", NexusEventData{})
	f.move(t, "trn_back")
	f.move(t, "trn_start")
	if j := f.job(t, old); !j.Settled {
		t.Fatalf("superseded running job 1 not settled: %+v", j)
	}

	a := f.nexus.artifact(old, "a.txt", []byte("late"))
	f.event(t, NexusEventArtifactsReady, old, "collecting", NexusEventData{Artifacts: []domain.NexusArtifact{a}})
	f.event(t, NexusEventFinished, old, "done", NexusEventData{})

	f.assertNoSideEffects(t)
	w := f.itemNow(t)
	if w.CurrentStepID != stepBuild {
		t.Fatalf("item at %s, want %s", w.CurrentStepID, stepBuild)
	}
	if fields := decodeFieldsMap(w.Fields); fields["nexus_job_id"] != latest || fields["nexus_job_state"] != "pending" {
		t.Fatalf("item fields = %v", fields)
	}
	if j := f.job(t, old); j.ArtifactsPosted || j.ResultPosted || j.Transitioned {
		t.Fatalf("job 1 = %+v", j)
	}
	if j := f.job(t, latest); j.Settled {
		t.Fatalf("job 2 = %+v", j)
	}
}

func TestNexus_SyncDoesNotResubmitOrPostAfterItemMovedOn(t *testing.T) {
	t.Run("submit_failed", func(t *testing.T) {
		f := newNexusFixture(t, buildHook)
		f.nexus.submitErr = errors.New("connection refused")
		f.move(t, "trn_start")
		f.move(t, "trn_back")
		f.nexus.submitErr = nil
		f.chat.reset() // the submit-failure notice
		before := f.itemNow(t)
		if _, moved, jobs, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID); err != nil || moved || len(jobs) != 1 || !jobs[0].Settled {
			t.Fatalf("sync = moved %t %+v, %v", moved, jobs, err)
		}
		if len(f.nexus.submitted) != 0 {
			t.Fatalf("resubmitted: %v", f.nexus.submitted)
		}
		f.assertNoSideEffects(t)
		if w := f.itemNow(t); w.CurrentStepID != stepDev || !w.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("item changed: %+v", w)
		}
	})
	t.Run("done", func(t *testing.T) {
		f := newNexusFixture(t, buildHook)
		f.move(t, "trn_start")
		const job = "flow-wi_abc123-1"
		a := f.nexus.artifact(job, "a.txt", []byte("late"))
		f.nexus.finish(job, "done", []domain.NexusArtifact{a})
		f.move(t, "trn_back")
		before := f.itemNow(t)
		if _, moved, jobs, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID); err != nil || moved || len(jobs) != 1 || !jobs[0].Settled {
			t.Fatalf("sync = moved %t %+v, %v", moved, jobs, err)
		}
		f.assertNoSideEffects(t)
		if w := f.itemNow(t); w.CurrentStepID != stepDev || !w.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("item changed: %+v", w)
		}
		if j := f.job(t, job); j.ResultPosted || j.Transitioned {
			t.Fatalf("job = %+v", j)
		}
	})
}

func TestNexus_SubmitConflictReadsTheJob(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.nexus.jobs["flow-wi_abc123-1"] = &domain.NexusJobStatus{ID: "flow-wi_abc123-1", State: "running", Build: true}
	f.move(t, "trn_start")
	if j := f.job(t, "flow-wi_abc123-1"); j.State != "running" {
		t.Fatalf("job = %+v", j)
	}
}

func TestNexus_SubmitFailureAndSync(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.nexus.submitErr = errors.New("connection refused")
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	if j := f.job(t, job); j.State != domain.NexusJobSubmitFailed || !strings.Contains(j.Error, "connection refused") {
		t.Fatalf("job = %+v", j)
	}
	if e := stringField(f.itemNow(t).Fields, "last_hook_error"); !strings.Contains(e, "flow items sync wi_abc123") {
		t.Fatalf("last_hook_error = %q", e)
	}

	f.nexus.submitErr = nil
	if _, _, jobs, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID); err != nil || len(jobs) != 1 || jobs[0].State != "pending" {
		t.Fatalf("sync = %+v, %v", jobs, err)
	}
	if stringField(f.itemNow(t).Fields, "last_hook_error") != "" {
		t.Fatal("last_hook_error not cleared")
	}

	// The job ended while Flow heard nothing: sync handles it.
	f.nexus.finish(job, "done", []domain.NexusArtifact{})
	item, moved, jobs, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID)
	if err != nil || !moved || item.CurrentStepID != stepOK || !jobs[0].Settled {
		t.Fatalf("sync after the end: item=%+v moved=%t jobs=%+v err=%v", item, moved, jobs, err)
	}
}

func TestNexus_SupersededSubmitFailureIsNotRetried(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.nexus.submitErr = errors.New("422 bad spec one")
	f.move(t, "trn_start")
	const old, latest = "flow-wi_abc123-1", "flow-wi_abc123-2"
	if j := f.job(t, old); j.State != domain.NexusJobSubmitFailed || j.Settled {
		t.Fatalf("job 1 = %+v", j)
	}

	// The item is sent round again: job 2 replaces job 1.
	f.nexus.submitErr = nil
	f.move(t, "trn_back")
	f.move(t, "trn_start")
	if j := f.job(t, old); !j.Settled {
		t.Fatalf("superseded job 1 not settled: %+v", j)
	}
	if j := f.job(t, latest); j.State != "pending" {
		t.Fatalf("job 2 = %+v", j)
	}

	// Sync reads job 2 and leaves job 1 alone.
	if _, _, _, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(f.nexus.submitted) != 1 || f.nexus.submitted[0]["id"] != latest {
		t.Fatalf("submitted = %v", f.nexus.submitted)
	}
	if e := stringField(f.itemNow(t).Fields, "last_hook_error"); e != "" {
		t.Fatalf("last_hook_error = %q", e)
	}
}

func TestNexus_SyncSettlesSupersededSubmitFailures(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.nexus.submitErr = errors.New("422 bad spec one")
	f.move(t, "trn_start")
	const old, latest = "flow-wi_abc123-1", "flow-wi_abc123-2"
	f.nexus.submitErr = nil
	f.move(t, "trn_back")
	f.move(t, "trn_start")
	// An item recorded before superseded jobs were settled at submit.
	if _, err := f.svc.updateNexusJob(context.Background(), old, func(j *domain.NexusJob) { j.Settled = false }); err != nil {
		t.Fatal(err)
	}

	f.nexus.submitErr = errors.New("would resubmit")
	if _, _, jobs, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID); err != nil || len(jobs) != 2 {
		t.Fatalf("sync = %+v, %v", jobs, err)
	}
	if j := f.job(t, old); !j.Settled || j.State != domain.NexusJobSubmitFailed {
		t.Fatalf("job 1 = %+v", j)
	}
	if len(f.nexus.submitted) != 1 || f.nexus.submitted[0]["id"] != latest {
		t.Fatalf("submitted = %v", f.nexus.submitted)
	}
	if e := stringField(f.itemNow(t).Fields, "last_hook_error"); strings.Contains(e, old) || strings.Contains(e, "would resubmit") {
		t.Fatalf("last_hook_error = %q", e)
	}
}

func TestNexus_SyncSettleOutlivesTheCaller(t *testing.T) {
	f := newNexusFixture(t, attachHook)
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	a := f.nexus.artifact(job, "app.apk", bytes.Repeat([]byte("x"), 1024))
	f.nexus.finish(job, "done", []domain.NexusArtifact{a})

	// The caller goes away while the artifact is uploaded.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.chat.onUpload = cancel
	_, _, _, _ = f.svc.SyncNexusJobs(ctx, f.item.ID)

	if ctx.Err() == nil {
		t.Fatal("upload never ran")
	}
	if len(f.chat.uploads) != 1 {
		t.Fatalf("uploads = %d, want 1", len(f.chat.uploads))
	}
	notices := f.chat.all()
	if len(notices) != 2 || len(notices[0].AttachmentIDs) != 1 {
		t.Fatalf("notices = %+v", notices)
	}
	if j := f.job(t, job); !j.Settled {
		t.Fatalf("job = %+v", j)
	}
	if w := f.itemNow(t); w.CurrentStepID != stepOK {
		t.Fatalf("item at %s, want %s", w.CurrentStepID, stepOK)
	}
}

func TestNexus_MissingFieldFailsTheSubmit(t *testing.T) {
	f := newNexusFixture(t, `{"job":{"build":{"ref":"{{field.nope}}"}},"on_success":"build_ok"}`)
	f.move(t, "trn_start")
	if len(f.nexus.submitted) != 0 {
		t.Fatal("submitted")
	}
	if j := f.job(t, "flow-wi_abc123-1"); j.State != domain.NexusJobSubmitFailed || !strings.Contains(j.Error, "field.nope") {
		t.Fatalf("job = %+v", j)
	}
}

func TestNexus_EmptyFieldIsSubmitted(t *testing.T) {
	f := newNexusFixture(t, `{"job":{"build":{"params":{"takes":"{{field.takes}}"}}},"on_success":"build_ok"}`)
	f.item.Fields = json.RawMessage(`{"takes":""}`)
	if err := f.store.UpdateWorkItem(context.Background(), f.item); err != nil {
		t.Fatal(err)
	}
	f.move(t, "trn_start")
	if len(f.nexus.submitted) != 1 {
		t.Fatalf("submitted = %v, job = %+v", f.nexus.submitted, f.job(t, "flow-wi_abc123-1"))
	}
	build, _ := f.nexus.submitted[0]["build"].(map[string]any)
	params, _ := build["params"].(map[string]any)
	if takes, ok := params["takes"]; !ok || takes != "" {
		t.Fatalf("build = %v", build)
	}
}

func TestExpandNexusValue_Fields(t *testing.T) {
	for _, tc := range []struct {
		name, fields, in, want string
		fails                  bool
	}{
		{name: "text", fields: `{"takes":"1,2"}`, in: "{{field.takes}}", want: "1,2"},
		{name: "text is trimmed", fields: `{"takes":" 1,2 "}`, in: "{{field.takes}}", want: "1,2"},
		{name: "empty", fields: `{"takes":""}`, in: "{{field.takes}}", want: ""},
		{name: "empty inside text", fields: `{"takes":""}`, in: "takes={{ field.takes }};", want: "takes=;"},
		{name: "blank", fields: `{"takes":"  "}`, in: "{{field.takes}}", want: "  "},
		{name: "missing", fields: `{"other":""}`, in: "{{field.takes}}", fails: true},
		{name: "no fields", fields: ``, in: "{{field.takes}}", fails: true},
		{name: "null", fields: `{"takes":null}`, in: "{{field.takes}}", fails: true},
		{name: "number", fields: `{"takes":3}`, in: "{{field.takes}}", fails: true},
		{name: "bool", fields: `{"takes":false}`, in: "{{field.takes}}", fails: true},
		{name: "list", fields: `{"takes":[]}`, in: "{{field.takes}}", fails: true},
		{name: "empty then missing", fields: `{"other":""}`, in: "{{field.other}}{{field.takes}}", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := expandNexusValue(tc.in, &domain.WorkItem{ID: "wi_x", Fields: json.RawMessage(tc.fields)})
			if tc.fails {
				if err == nil || !strings.Contains(err.Error(), `no string field "takes"`) {
					t.Fatalf("got %q, err = %v", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, err = %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestNexus_ChatFailureIsRetried(t *testing.T) {
	f := newNexusFixture(t, `{"job":{"steps":[]},"on_success":"build_ok"}`)
	f.svc.nexus.retryDelays = []time.Duration{0}
	f.chat.failPosts = 1
	f.move(t, "trn_start")
	f.event(t, NexusEventFinished, "flow-wi_abc123-1", "done", NexusEventData{})
	if n := f.chat.all(); len(n) != 1 || f.itemNow(t).CurrentStepID != stepOK {
		t.Fatalf("notices = %+v", n)
	}
}

func TestNexus_StartReplaysAndSettles(t *testing.T) {
	f := newNexusFixture(t, `{"job":{"steps":[]},"on_success":"build_ok"}`)
	ctx := context.Background()
	f.svc.StartNexus(ctx)
	f.svc.waitNexus()
	if len(f.nexus.replays) != 0 {
		t.Fatalf("replay without any job: %v", f.nexus.replays)
	}
	f.move(t, "trn_start")
	if err := f.store.RecordNexusWebhookEvent(ctx, "wh_flow", "msg_flow_000000000007", "job.started"); err != nil {
		t.Fatal(err)
	}
	// The end was stored but not handled (Flow stopped).
	if _, err := f.svc.updateNexusJob(ctx, "flow-wi_abc123-1", func(j *domain.NexusJob) { j.State = "done" }); err != nil {
		t.Fatal(err)
	}
	f.svc.StartNexus(ctx)
	f.svc.waitNexus()
	if !slices.Equal(f.nexus.replays, []string{"wh_flow@msg_flow_000000000007"}) {
		t.Fatalf("replays = %v", f.nexus.replays)
	}
	if f.itemNow(t).CurrentStepID != stepOK {
		t.Fatal("unsettled job not settled at start")
	}
}

// Every subscription is asked for its own missed events; one that fails does
// not keep the others from being asked.
func TestNexus_StartReplaysEverySubscription(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	ctx := context.Background()
	f.svc.nexus.subscriptionIDs = []string{"wh_down", "wh_a", "wh_b"}
	f.nexus.replayErr = map[string]error{"wh_down": errors.New("connection refused")}
	f.move(t, "trn_start")
	if err := f.store.RecordNexusWebhookEvent(ctx, "wh_a", "msg_a_000000000007", "job.started"); err != nil {
		t.Fatal(err)
	}
	f.svc.StartNexus(ctx)
	f.svc.waitNexus()
	slices.Sort(f.nexus.replays)
	if !slices.Equal(f.nexus.replays, []string{"wh_a@msg_a_000000000007", "wh_b@", "wh_down@"}) {
		t.Fatalf("replays = %v", f.nexus.replays)
	}
}

// submitFailedNotices returns the submit-failure notices posted so far.
func (f *nexusFixture) submitFailedNotices() []domain.ChatNotice {
	var out []domain.ChatNotice
	for _, n := range f.chat.all() {
		if strings.Contains(n.Content, "was not submitted") {
			out = append(out, n)
		}
	}
	return out
}

func TestNexus_SubmitFailurePostsOneNotice(t *testing.T) {
	for name, tc := range map[string]struct {
		hook, want, hint string
		err              error
	}{
		"refused":       {buildHook, "Nexus refused the job as not valid", "flow items sync wi_abc123", fmt.Errorf("%w: 422 bad spec", domain.ErrValidation)},
		"unreachable":   {buildHook, "Nexus could not be reached", "flow items sync wi_abc123", errors.New("dial tcp: connection refused")},
		"missing field": {`{"job":{"build":{"ref":"{{field.nope}}"}},"on_success":"build_ok","on_failure":"build_failed"}`, "field.nope", "take the transition again", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newNexusFixture(t, tc.hook)
			f.nexus.submitErr = tc.err
			f.move(t, "trn_start")
			n := f.submitFailedNotices()
			if len(n) != 1 {
				t.Fatalf("notices = %+v, want 1", f.chat.all())
			}
			c := n[0].Content
			for _, want := range []string{"@app-lead", "wi_abc123 (Build it)", "flow-wi_abc123-1", tc.want, tc.hint, "stays at its step"} {
				if !strings.Contains(c, want) {
					t.Errorf("notice %q lacks %q", c, want)
				}
			}
			if n[0].Channel != "app" || len(n[0].Mentions) != 1 || n[0].Mentions[0] != "app-lead" {
				t.Fatalf("notice = %+v", n[0])
			}
			// The failure does not take on_failure: the item waits for sync.
			if w := f.itemNow(t); w.CurrentStepID != stepBuild {
				t.Fatalf("item at %s, want %s", w.CurrentStepID, stepBuild)
			}
			// A sync that fails again (or that cannot submit) posts nothing.
			_, _, _, _ = f.svc.SyncNexusJobs(context.Background(), f.item.ID)
			_, _, _, _ = f.svc.SyncNexusJobs(context.Background(), f.item.ID)
			if n := f.submitFailedNotices(); len(n) != 1 {
				t.Fatalf("notices after sync = %d, want 1", len(n))
			}
		})
	}
}

func TestNexus_SubmitFailureNoticeIsKeyedByJob(t *testing.T) {
	// The notice is keyed by job: a post repeated for the same job (two
	// syncs racing, a reset job state) is dropped by the chat service.
	f := newNexusFixture(t, buildHook)
	f.nexus.submitErr = errors.New("connection refused")
	f.move(t, "trn_start")
	if _, err := f.svc.updateNexusJob(context.Background(), "flow-wi_abc123-1", func(j *domain.NexusJob) { j.State = domain.NexusJobSubmitting }); err != nil {
		t.Fatal(err)
	}
	_, _, _, _ = f.svc.SyncNexusJobs(context.Background(), f.item.ID)
	if n := f.submitFailedNotices(); len(n) != 1 {
		t.Fatalf("notices = %d, want 1", len(n))
	}
}

func TestNexus_NewJobAfterSubmitFailureGetsItsOwnNotice(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.nexus.submitErr = errors.New("connection refused")
	f.move(t, "trn_start")
	f.move(t, "trn_back")
	f.move(t, "trn_start")
	n := f.submitFailedNotices()
	if len(n) != 2 || !strings.Contains(n[1].Content, "flow-wi_abc123-2") {
		t.Fatalf("notices = %+v", n)
	}
}

func TestNexus_SubmitFailureNoticeFailedPostKeepsTheTransition(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	f.nexus.submitErr = errors.New("connection refused")
	f.chat.failPosts = 1
	f.move(t, "trn_start") // fails the test if the transition fails
	if w := f.itemNow(t); w.CurrentStepID != stepBuild {
		t.Fatalf("item at %s", w.CurrentStepID)
	}
	if j := f.job(t, "flow-wi_abc123-1"); j.State != domain.NexusJobSubmitFailed {
		t.Fatalf("job = %+v", j)
	}
}

func TestNexus_SubmitFailureWithoutChannelPostsNothing(t *testing.T) {
	f := newNexusFixture(t, buildHook)
	if _, err := f.store.PatchWorkItem(context.Background(), f.item.ID, &domain.WorkItemPatch{
		FieldsPatch: map[string]json.RawMessage{"notify_channel": nil},
	}); err != nil {
		t.Fatal(err)
	}
	f.nexus.submitErr = errors.New("connection refused")
	f.move(t, "trn_start")
	if n := f.chat.all(); len(n) != 0 {
		t.Fatalf("notices = %+v, want none without a channel", n)
	}
	if j := f.job(t, "flow-wi_abc123-1"); j.State != domain.NexusJobSubmitFailed {
		t.Fatalf("job = %+v", j)
	}
	if e := stringField(f.itemNow(t).Fields, "last_hook_error"); !strings.Contains(e, "flow items sync") {
		t.Fatalf("last_hook_error = %q", e)
	}
}
