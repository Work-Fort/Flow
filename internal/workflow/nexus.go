// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// The Nexus integration: a "nexus" hook with the action "submit_job" submits
// a job when its transition commits. Nexus pushes the job's events to
// POST /v1/webhooks/nexus (see HandleNexusEvent); when the job ends, Flow
// copies its artifacts to chat, posts the result and takes the hook's
// on_success or on_failure transition. Nothing polls: what a restart missed
// comes back through a replay (StartNexus) or `flow items sync`.

// nexusActor is who takes the success and failure transitions.
const nexusActor = "system:nexus"

// Nexus event types (Standard Webhooks "type").
const (
	NexusEventSubmitted      = "job.submitted"
	NexusEventStarted        = "job.started"
	NexusEventStepFinished   = "job.step_finished"
	NexusEventArtifactsReady = "job.artifacts_ready"
	NexusEventFinished       = "job.finished"
)

// nexusRetryDelays are the waits between the attempts to settle a job whose
// outcome could not be handled (Nexus or chat unreachable). After the last
// one, the job is settled at the next start of Flow or by `flow items sync`.
var nexusRetryDelays = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}

// nexusArtifactTimeout bounds the copy of one artifact.
const nexusArtifactTimeout = 10 * time.Minute

// NexusSyncBudget is how long a request that syncs an item's Nexus jobs may
// take to answer: a settle copies artifacts, each within nexusArtifactTimeout.
const NexusSyncBudget = nexusArtifactTimeout + 30*time.Second

// nexusSubmitTimeout bounds a job submit.
const nexusSubmitTimeout = 30 * time.Second

// nexusState is the Service's Nexus connection and the jobs it is settling.
type nexusState struct {
	client          domain.NexusJobs
	subscriptionIDs []string // without runtime settings for Nexus
	retryDelays     []time.Duration
	// deviceRetry is the delay schedule of a job waiting for a leased
	// remote device; deviceWaiting has the jobs whose retry loop runs.
	deviceRetry   deviceRetryBackoff
	deviceWaiting map[string]bool
	deviceWG      sync.WaitGroup
	// baseCtx is Flow's background context (StartNexus); the device retry
	// loops end with it.
	baseCtx context.Context

	// workerJobs wakes the requests that wait for a worker's job.
	workerJobs jobSignal

	mu       sync.Mutex
	rowLocks map[string]*sync.Mutex
	settling map[string]*settleRun
	wg       sync.WaitGroup
}

type settleRun struct {
	again bool
}

// WithNexus connects the Nexus job API. subscriptionIDs are Flow's webhook
// subscriptions in Nexus, one per node (for the replay at start).
func (s *Service) WithNexus(client domain.NexusJobs, subscriptionIDs ...string) *Service {
	if client == nil {
		return s
	}
	s.nexus = &nexusState{
		client: client, subscriptionIDs: subscriptionIDs, retryDelays: nexusRetryDelays,
		rowLocks: map[string]*sync.Mutex{}, settling: map[string]*settleRun{},
		deviceRetry: defaultDeviceRetryBackoff, deviceWaiting: map[string]bool{},
	}
	return s
}

// pinnedURL returns nexusURL, or the URL of the default Nexus as it is now. That
// is what a job is stored with, so that another default never moves it.
func (n *nexusState) pinnedURL(nexusURL string) string {
	if nexusURL != "" {
		return nexusURL
	}
	if _, ok := n.client.(domain.NexusJobsRouter); !ok {
		return "" // there is only the one server
	}
	if wb, ok := n.client.(domain.NexusWebBase); ok {
		return domain.NormalizeNexusURL(wb.WebBaseURL())
	}
	return ""
}

// subscriptions returns Flow's webhook subscriptions.
func (s *Service) subscriptions() []string {
	if n := s.nexusSettings(); n != nil {
		return n.WebhookSubscriptions
	}
	return s.nexus.subscriptionIDs
}

// jobSubscription returns the subscription that the events of a new job come from,
// or "" if Flow can't know it.
func (s *Service) jobSubscription() string {
	if n := s.nexusSettings(); n != nil && len(n.WebhookSubscriptions) == 1 && len(n.JobURLs()) == 1 {
		return n.WebhookSubscriptions[0]
	}
	return ""
}

// submitClientFor returns the client to submit a job of inst to the Nexus at
// nexusURL with ("": the default one). A URL the daemon does not list is
// ErrValidation, one it does not list for inst or its project
// ErrPermissionDenied.
func (n *nexusState) submitClientFor(nexusURL string, inst *domain.WorkflowInstance) (domain.NexusJobs, error) {
	r, ok := n.client.(domain.NexusJobsRouter)
	if nexusURL == "" || !ok {
		return n.clientFor(nexusURL)
	}
	return r.ForURLFor(nexusURL, inst.ProjectID, inst.ID)
}

// clientFor returns the client of the Nexus at nexusURL ("": the default one),
// to read a job there; submitClientFor is the one to submit with. A URL the
// daemon does not list is ErrValidation.
func (n *nexusState) clientFor(nexusURL string) (domain.NexusJobs, error) {
	if nexusURL == "" {
		return n.client, nil
	}
	r, ok := n.client.(domain.NexusJobsRouter)
	if !ok {
		return nil, fmt.Errorf("%w: nexus_url %q: jobs can only go to the default Nexus", domain.ErrValidation, nexusURL)
	}
	return r.ForURL(nexusURL)
}

// webBase returns the URL that relative links to a job at nexusURL resolve
// against (domain.NexusWebBase), or "".
func (n *nexusState) webBase(nexusURL string) string {
	client, err := n.clientFor(nexusURL)
	if err != nil {
		return ""
	}
	if wb, ok := client.(domain.NexusWebBase); ok {
		return wb.WebBaseURL()
	}
	return ""
}

// getJob reads j from the Nexus it was submitted to.
func (n *nexusState) getJob(ctx context.Context, j *domain.NexusJob) (*domain.NexusJobStatus, error) {
	client, err := n.clientFor(j.NexusURL)
	if err != nil {
		return nil, err
	}
	return client.GetJob(ctx, j.JobID)
}

// waitNexus waits for the background settles (tests).
func (s *Service) waitNexus() {
	if s.nexus != nil {
		s.nexus.wg.Wait()
	}
}

// --- configuration ---

// nexusHookConfig is the config of a "nexus" "submit_job" hook.
type nexusHookConfig struct {
	// Job is the Nexus job document. Flow sets its id and its flow.item and
	// flow.instance labels. String values may hold {{item.id}},
	// {{item.instance_id}} and {{field.NAME}} (a string field of the item,
	// which may be empty).
	Job json.RawMessage `json:"job"`
	// NexusURL is the Nexus the job goes to, one of the daemon's
	// --nexus-jobs-url for the item's instance or project. Empty is the
	// instance's, else the default one.
	NexusURL string `json:"nexus_url,omitempty"`
	// OnSuccess and OnFailure are the keys of the transitions to take when
	// the job ends done, or failed or cancelled. Empty takes none.
	OnSuccess string `json:"on_success"`
	OnFailure string `json:"on_failure"`
	// Artifacts says which of the job's artifacts are attached to chat;
	// it replaces the instance's policy. Nil inherits it.
	Artifacts *domain.NexusArtifactPolicy `json:"artifacts,omitempty"`
}

// emptyJobSlot returns the key of the slot that the config of a submit_job hook has in
// place of its job, or "".
func emptyJobSlot(config json.RawMessage) string {
	var cfg struct {
		Job any `json:"job"`
	}
	_ = json.Unmarshal(config, &cfg)
	if ref, ok := cfg.Job.(string); ok && domain.IsSlotRef(ref) {
		return domain.SlotKey(ref)
	}
	return ""
}

// nexusInstanceConfig is an instance's "nexus" integration config.
type nexusInstanceConfig struct {
	// Owner is the job owner when the job document has none. Jobs with an
	// output sink never use it (see withSinkOwner).
	Owner string `json:"owner"`
	// Job holds defaults for every job of the instance; a hook's job
	// document overrides them key by key.
	Job json.RawMessage `json:"job"`
	// NexusURL is the Nexus of hooks that name none. Workers' jobs don't use
	// it: each of the job_profiles has its own.
	NexusURL string `json:"nexus_url,omitempty"`
	// Artifacts is the artifact attach policy of hooks that have none.
	Artifacts *domain.NexusArtifactPolicy `json:"artifacts,omitempty"`
}

// nexusArtifactPolicy resolves a hook's artifact policy: its own, else the
// instance's, else nil (the defaults). An invalid policy is an error.
func nexusArtifactPolicy(inst *domain.WorkflowInstance, cfg nexusHookConfig) (*domain.NexusArtifactPolicy, error) {
	p := cfg.Artifacts
	if p == nil {
		p = nexusInstance(inst).Artifacts
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func nexusInstance(inst *domain.WorkflowInstance) nexusInstanceConfig {
	var cfg nexusInstanceConfig
	if inst == nil {
		return cfg
	}
	for _, ic := range inst.IntegrationConfigs {
		if strings.EqualFold(ic.AdapterType, "nexus") && len(ic.Config) > 0 {
			_ = json.Unmarshal(ic.Config, &cfg)
		}
	}
	return cfg
}

var nexusPlaceholder = regexp.MustCompile(`\{\{\s*(item\.id|item\.instance_id|field\.[A-Za-z0-9_]+)\s*\}\}`)

// nexusFieldValue returns the item's string field key and whether the item has
// one; a null or a value of another type is none. Surrounding space is trimmed,
// but an empty or blank string is a value and is returned as it is.
func nexusFieldValue(fields json.RawMessage, key string) (string, bool) {
	s, ok := decodeFieldsMap(fields)[key].(string)
	if trimmed := strings.TrimSpace(s); trimmed != "" {
		s = trimmed
	}
	return s, ok
}

// expandNexusValue replaces the placeholders in every string of v.
func expandNexusValue(v any, item *domain.WorkItem) (any, error) {
	switch x := v.(type) {
	case string:
		var err error
		out := nexusPlaceholder.ReplaceAllStringFunc(x, func(m string) string {
			name := strings.TrimSpace(strings.Trim(m, "{}"))
			switch {
			case name == "item.id":
				return item.ID
			case name == "item.instance_id":
				return item.InstanceID
			default:
				field := strings.TrimPrefix(name, "field.")
				val, ok := nexusFieldValue(item.Fields, field)
				if !ok && err == nil {
					err = fmt.Errorf("job: {{field.%s}}: the item has no string field %q", field, field)
				}
				return val
			}
		})
		return out, err
	case map[string]any:
		for k, e := range x {
			ev, err := expandNexusValue(e, item)
			if err != nil {
				return nil, err
			}
			x[k] = ev
		}
		return x, nil
	case []any:
		for i, e := range x {
			ev, err := expandNexusValue(e, item)
			if err != nil {
				return nil, err
			}
			x[i] = ev
		}
		return x, nil
	}
	return v, nil
}

// buildNexusJobSpec merges the instance's defaults and the hook's job
// document and sets the job's ID and labels.
func buildNexusJobSpec(inst *domain.WorkflowInstance, cfg nexusHookConfig, item *domain.WorkItem, jobID string) (json.RawMessage, bool, error) {
	ic := nexusInstance(inst)
	doc := map[string]any{}
	for _, raw := range []json.RawMessage{ic.Job, cfg.Job} {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		if err := checkReservedJobKeys(raw); err != nil {
			return nil, false, err
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, false, fmt.Errorf("job: not a JSON object: %w", err)
		}
		for k, v := range m {
			doc[k] = v
		}
	}
	if len(doc) == 0 {
		return nil, false, errors.New("job: the hook has no job document")
	}
	if _, ok := doc["owner"]; !ok && strings.TrimSpace(ic.Owner) != "" {
		doc["owner"] = strings.TrimSpace(ic.Owner)
	}
	expanded, err := expandNexusValue(doc, item)
	if err != nil {
		return nil, false, err
	}
	doc = expanded.(map[string]any)
	doc["id"] = jobID
	labels := map[string]any{}
	if l, ok := doc["labels"].(map[string]any); ok {
		labels = l
	}
	labels[domain.NexusLabelItem] = item.ID
	labels[domain.NexusLabelInstance] = item.InstanceID
	doc["labels"] = labels
	_, build := doc["build"]
	raw, err := json.Marshal(doc)
	return raw, build && doc["build"] != nil, err
}

// nexusJobID names the seq-th job of an item.
func nexusJobID(itemID string, seq int) string {
	return fmt.Sprintf("flow-%s-%d", itemID, seq)
}

// --- submit ---

// submitNexusJob runs a "nexus" "submit_job" hook: the transition rec has
// committed and the item waits in rec.ToStepID for the job. A failure is
// recorded on the item (last_hook_error) and in the audit log; `flow items
// sync` submits a job that failed to submit again.
func (s *Service) submitNexusJob(ctx context.Context, inst *domain.WorkflowInstance, h domain.IntegrationHook, item *domain.WorkItem, rec *domain.TransitionHistory) {
	if slot := emptyJobSlot(h.Config); slot != "" {
		log.Info("nexus hook skipped: its job is not chosen yet", "work_item", item.ID, "slot", slot)
		return
	}
	if s.nexus == nil {
		err := errors.New("nexus submit_job: Nexus is not configured (--nexus-jobs-url)")
		log.Warn("nexus hook skipped", "work_item", item.ID, "err", err)
		s.recordHookError(ctx, item, err)
		return
	}
	var cfg nexusHookConfig
	if len(h.Config) > 0 {
		if err := json.Unmarshal(h.Config, &cfg); err != nil {
			s.recordHookError(ctx, item, fmt.Errorf("nexus submit_job: bad hook config: %w", err))
			return
		}
	}
	existing, err := s.store.ListNexusJobsByWorkItem(ctx, item.ID)
	if err != nil {
		s.recordHookError(ctx, item, fmt.Errorf("nexus submit_job: %w", err))
		return
	}
	seq, err := s.store.NextNexusJobSeq(ctx, item.ID)
	if err != nil {
		s.recordHookError(ctx, item, fmt.Errorf("nexus submit_job: %w", err))
		return
	}
	policy, policyErr := nexusArtifactPolicy(inst, cfg)
	nexusURL := firstNonEmpty(domain.NormalizeNexusURL(cfg.NexusURL), domain.NormalizeNexusURL(nexusInstance(inst).NexusURL))
	// Until the job is recorded, the settings keep the destination it gets.
	release := s.admit()
	defer func() { release() }()
	nexusURL = s.nexus.pinnedURL(nexusURL)
	_, urlErr := s.nexus.submitClientFor(nexusURL, inst)
	if urlErr != nil {
		nexusURL = ""
	}
	project, projectSource, projectErr := s.jobHiveProject(ctx, inst)
	rcfg, _ := runtimeConfig(inst)
	devices, principal, devErr := s.resolveRemoteDevices(ctx, rcfg, inst, item)
	var job *domain.NexusJob
	for range 3 {
		jobID := nexusJobID(item.ID, seq)
		spec, build, specErr := buildNexusJobSpec(inst, cfg, item, jobID)
		if specErr == nil && devErr != nil {
			spec, specErr = nil, fmt.Errorf("remote_devices: %w", devErr)
		}
		if specErr == nil {
			spec, specErr = withJobRemoteDevices(spec, devices, principal)
		}
		if specErr == nil && policyErr != nil {
			spec, specErr = nil, policyErr
		}
		if specErr == nil && urlErr != nil {
			spec, specErr = nil, urlErr
		}
		var owner Approver
		if specErr == nil {
			spec, owner, specErr = withSinkOwner(spec, rec)
		}
		if specErr == nil && projectErr != nil {
			spec, specErr = nil, projectErr
		}
		if specErr == nil {
			if spec, specErr = withHiveProject(spec, project); specErr != nil {
				spec = nil
			}
		}
		job = &domain.NexusJob{
			JobID: jobID, WorkItemID: item.ID, InstanceID: item.InstanceID, Seq: seq,
			WaitStepID: rec.ToStepID, OnSuccess: strings.TrimSpace(cfg.OnSuccess), OnFailure: strings.TrimSpace(cfg.OnFailure),
			Build: build, Spec: spec, ArtifactPolicy: policy, State: domain.NexusJobSubmitting,
			Owner: owner.Principal, OwnerKind: owner.Kind, NexusURL: nexusURL, HiveProjectID: project,
			WebhookSubscriptionID: s.jobSubscription(),
		}
		if specErr != nil {
			job.State, job.Error = domain.NexusJobSubmitFailed, specErr.Error()
		}
		err = s.store.CreateNexusJob(ctx, job)
		if !errors.Is(err, domain.ErrAlreadyExists) {
			break
		}
		seq++
	}
	release()
	if err != nil {
		s.recordHookError(ctx, item, fmt.Errorf("nexus submit_job: record job: %w", err))
		return
	}
	// The new job replaces all the item's earlier jobs: sync must not submit
	// their stale specs again, and their late events must not post to chat or
	// take a transition away from the new job.
	s.settleSupersededNexusJobs(ctx, existing, job.Seq)
	if job.State == domain.NexusJobSubmitFailed {
		s.nexusSubmitFailed(ctx, inst, item, job, flowError{errors.New(job.Error)}, true)
		return
	}
	if project != "" {
		log.Info("nexus job bound to its hive project", "job", job.JobID, "hive_project", project, "source", projectSource)
	}
	s.sendNexusJob(ctx, inst, item, job)
}

// sendNexusJob submits a recorded job. Nexus answers 409 for a job ID it
// has: the earlier submit did arrive, so the job is read instead.
func (s *Service) sendNexusJob(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, job *domain.NexusJob) {
	if job.OwnerKind == "" && specHasSink(job.Spec) {
		// Recorded by a Flow that took the owner from the job document.
		if _, err := s.updateNexusJob(ctx, job.JobID, func(j *domain.NexusJob) { j.Spec = nil }); err != nil {
			log.Warn("nexus job without a recorded owner not updated", "job", job.JobID, "err", err)
		}
		job.Spec = nil
		s.nexusSubmitFailed(ctx, inst, item, job, flowError{errors.New("the job uploads its outputs, but no owner was recorded when it was created")}, false)
		return
	}
	if err := checkJobScope(job, inst); err != nil {
		s.nexusSubmitFailed(ctx, inst, item, job, flowError{err}, false)
		return
	}
	client, err := s.nexus.submitClientFor(job.NexusURL, inst)
	if errors.Is(err, domain.ErrNexusBlocked) {
		s.nexusJobBlocked(ctx, item, job)
		return
	}
	if err != nil { // the daemon no longer lists it, or not for this instance
		s.nexusSubmitFailed(ctx, inst, item, job, flowError{err}, false)
		return
	}
	sctx, cancel := context.WithTimeout(ctx, nexusSubmitTimeout)
	defer cancel()
	asked := jobRemoteDevices(job.Spec)
	st, err := client.SubmitJob(sctx, job.Spec)
	submitted := err == nil
	if errors.Is(err, domain.ErrAlreadyExists) {
		submitErr := err
		st, err = client.GetJob(sctx, job.JobID)
		if len(asked) > 0 && errors.Is(err, domain.ErrNotFound) {
			// The 409 was not about the job ID: the device is leased.
			err = fmt.Errorf("%w: %s", domain.ErrRemoteDeviceBusy, submitErr.Error())
		}
	} else if len(asked) > 0 {
		err = jobRemoteDeviceError(err)
	}
	if errors.Is(err, domain.ErrNexusBlocked) {
		s.nexusJobBlocked(ctx, item, job)
		return
	}
	if errors.Is(err, domain.ErrRemoteDeviceBusy) {
		s.nexusDeviceBusy(ctx, inst, item, job, err)
		return
	}
	if err == nil {
		err = checkConfirmedScope(job, st)
	}
	if err != nil {
		s.nexusSubmitFailed(ctx, inst, item, job, err, false)
		return
	}
	updated, uerr := s.updateNexusJob(ctx, job.JobID, func(j *domain.NexusJob) {
		if nexusJobUnsubmitted(j.State) {
			j.State, j.Error = st.State, ""
		}
		j.Build = j.Build || st.Build
		keepAttempt(j, st)
	})
	if uerr != nil {
		log.Warn("nexus job submitted but not recorded", "job", job.JobID, "err", uerr)
		return
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventNexusJobSubmitted, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(auditJobOwner(map[string]any{"work_item_id": item.ID, "job_id": job.JobID, "state": st.State}, job)),
	})
	s.clearHookError(ctx, item)
	s.recordNexusOnItem(ctx, item, updated)
	if submitted && len(asked) > 0 {
		leases, err := client.JobRemoteDevices(sctx, job.JobID)
		if err != nil {
			log.Warn("remote device leases of a nexus job not read", "job", job.JobID, "err", err)
		}
		if len(leases) == 0 {
			leases = domain.AskedRemoteDevices(asked)
		}
		s.recordRemoteDeviceAttach(ctx, inst, item.ID, item.InstanceID, job.JobID, "", leases)
	}
	if domain.NexusJobTerminal(updated.State) {
		// A job that had already ended (a submit repeated after its end).
		s.settleNexusJobAsync(ctx, job.JobID)
	}
}

// nexusJobBlocked says on the item that its job isn't submitted yet. The job stays
// as it is: Nexus may even have it. See ReconcileNexusJobs.
func (s *Service) nexusJobBlocked(ctx context.Context, item *domain.WorkItem, job *domain.NexusJob) {
	log.Warn("nexus job is blocked", "work_item", item.ID, "job", job.JobID, "err", domain.ErrNexusBlocked)
	s.recordHookError(ctx, item, fmt.Errorf("nexus submit_job %s: %w; Flow goes on when it is approved", job.JobID, domain.ErrNexusBlocked))
}

// settleSupersededNexusJobs marks settled the unsettled jobs in jobs that are
// older than seq, whatever their state: a newer job of the item replaced them.
func (s *Service) settleSupersededNexusJobs(ctx context.Context, jobs []*domain.NexusJob, seq int) {
	for _, j := range jobs {
		if j.Settled || j.Seq >= seq {
			continue
		}
		if _, err := s.updateNexusJob(ctx, j.JobID, func(j *domain.NexusJob) { j.Settled = true }); err != nil {
			log.Warn("superseded nexus job not settled", "job", j.JobID, "err", err)
			continue
		}
		j.Settled = true
	}
}

// nexusSubmitFailed records that the job could not be submitted and posts
// one notice about it per job. The item stays at its waiting step (the
// job's on_failure is not taken), so that `flow items sync` can submit the
// same job again. created says the job was recorded as failed right away
// (its spec could not be built); otherwise the notice is posted only when
// the job was not submit_failed before, so a repeated sync that fails again
// posts nothing.
func (s *Service) nexusSubmitFailed(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, job *domain.NexusJob, err error, created bool) {
	msg := truncate(err.Error(), 600)
	log.Warn("nexus job not submitted", "work_item", item.ID, "job", job.JobID, "err", msg)
	public := publicJobError(err) // the item, the audit log and chat only get this
	first := created
	if updated, uerr := s.updateNexusJob(ctx, job.JobID, func(j *domain.NexusJob) {
		if !created {
			first = j.State != domain.NexusJobSubmitFailed
		}
		j.State, j.Error = domain.NexusJobSubmitFailed, msg
	}); uerr == nil {
		s.recordNexusOnItem(ctx, item, updated)
	}
	hint := nexusSubmitHint(item, job)
	s.recordHookError(ctx, item, fmt.Errorf("nexus submit_job %s: %s (%s)", job.JobID, public, hint))
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventNexusJobSubmitFailed, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(auditJobOwner(map[string]any{"work_item_id": item.ID, "job_id": job.JobID, "error": public}, job)),
	})
	if first {
		s.postNexusSubmitFailedNotice(ctx, inst, item, job, public)
	}
}

// nexusSubmitHint says how to submit the job again: a job with a spec is
// sent again by sync; one without needs other fields or another hook.
func nexusSubmitHint(item *domain.WorkItem, job *domain.NexusJob) string {
	if len(job.Spec) == 0 {
		return "fix the hook or the item's fields and take the transition again"
	}
	return "retry: flow items sync " + item.ID
}

// postNexusSubmitFailedNotice posts the job's submit-failure notice. Its
// idempotency key names the job, so a job gets one notice. A failed post is
// only logged: it must not fail the transition or the sync.
func (s *Service) postNexusSubmitFailedNotice(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, job *domain.NexusJob, reason string) {
	channel := s.nexusChannel(ctx, inst, item)
	if s.chat == nil || channel == "" {
		log.Info("nexus submit-failure notice not posted (no chat provider or channel)", "work_item", item.ID, "job", job.JobID)
		return
	}
	next := fmt.Sprintf("Submit it again: `flow items sync %s`.", item.ID)
	if len(job.Spec) == 0 {
		next = "Fix the hook or the item's fields, then take the transition again."
	}
	text := fmt.Sprintf(
		"⚠️ Nexus job %s for %s was not submitted: %s.\nThe item stays at its step and no job runs. %s",
		job.JobID, itemLabel(item), mdCode(reason, 400), next)
	if _, err := s.postNotice(context.WithoutCancel(ctx), inst, domain.ChatNotice{
		Channel: channel, Content: text, Mentions: notifyMentions(inst, item),
		IdempotencyKey: noticeKey("nexus:"+job.JobID+":submit-failed", channel),
	}, map[string]any{"work_item_id": item.ID, "job_id": job.JobID}); err != nil {
		log.Warn("nexus submit-failure notice not posted", "work_item", item.ID, "job", job.JobID, "err", err)
	}
}

// --- job records ---

func (s *Service) rowLock(jobID string) *sync.Mutex {
	s.nexus.mu.Lock()
	defer s.nexus.mu.Unlock()
	m, ok := s.nexus.rowLocks[jobID]
	if !ok {
		m = &sync.Mutex{}
		s.nexus.rowLocks[jobID] = m
	}
	return m
}

// updateNexusJob changes a stored job under its lock and returns it.
func (s *Service) updateNexusJob(ctx context.Context, jobID string, change func(*domain.NexusJob)) (*domain.NexusJob, error) {
	if s.nexus != nil {
		m := s.rowLock(jobID)
		m.Lock()
		defer m.Unlock()
	}
	j, err := s.store.GetNexusJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	change(j)
	if err := s.store.UpdateNexusJob(ctx, j); err != nil {
		return nil, err
	}
	if j.WorkerRun && s.nexus != nil {
		s.nexus.workerJobs.changed()
	}
	return j, nil
}

// recordNexusOnItem copies the job's ID and state into the item's fields and
// links the job. Whoever reads the item sees them, so nothing else of the job
// goes there; what an older Flow put there is removed.
func (s *Service) recordNexusOnItem(ctx context.Context, item *domain.WorkItem, j *domain.NexusJob) {
	if j == nil {
		return
	}
	raw := func(v any) json.RawMessage {
		if v == nil || v == "" {
			return nil
		}
		return mustMarshalJSON(v)
	}
	patch := map[string]json.RawMessage{
		"nexus_job_id": raw(j.JobID), "nexus_job_state": raw(j.State),
		"nexus_job_error": nil, "nexus_job_url": nil, "nexus_job_owner": nil, "nexus_artifacts": nil, "nexus_sink_receipt": nil,
	}
	updated, err := s.store.PatchWorkItem(ctx, j.WorkItemID, &domain.WorkItemPatch{FieldsPatch: patch})
	if err != nil {
		log.Warn("nexus job state not recorded on the item", "work_item", j.WorkItemID, "job", j.JobID, "err", err)
		return
	}
	if item != nil {
		item.Fields, item.UpdatedAt = updated.Fields, updated.UpdatedAt
	}
	_ = s.store.UpsertExternalLink(ctx, &domain.ExternalLink{
		WorkItemID: j.WorkItemID, ServiceType: "nexus_job", Adapter: "nexus", ExternalID: j.JobID,
	})
}

// --- events ---

// NexusEventData is the data object of a Nexus job event.
type NexusEventData struct {
	JobID       string                 `json:"job_id"`
	State       string                 `json:"state"`
	Labels      map[string]string      `json:"labels"`
	Error       string                 `json:"error"`
	ErrorDetail string                 `json:"error_detail"`
	Links       map[string]string      `json:"links"`
	Artifacts   []domain.NexusArtifact `json:"artifacts"`
	// Commit is the built commit (job.artifacts_ready).
	Commit string `json:"commit"`
	// SinkReceipt is the output sink's receipt (job.finished).
	SinkReceipt *domain.NexusSinkReceipt `json:"sink_receipt"`
}

// NexusEvent is one delivered Nexus job event.
type NexusEvent struct {
	WebhookID string
	// SubscriptionID is the subscription whose secret signed the event.
	SubscriptionID string
	Type           string
	Data           NexusEventData
}

// nexusWebURL returns the job's web link. An absolute link (Nexus has a
// public URL) is kept as it is; a relative one (no public URL set in Nexus)
// is resolved against base, the Nexus URL Flow calls. A relative link with
// no base to resolve it against gives "".
func nexusWebURL(links map[string]string, base string) string {
	w := strings.TrimSpace(links["web"])
	if w == "" {
		return ""
	}
	ref, err := url.Parse(w)
	if err != nil {
		return ""
	}
	if ref.IsAbs() {
		if ref.Scheme == "https" || ref.Scheme == "http" {
			return w
		}
		return ""
	}
	b, err := url.Parse(strings.TrimSpace(base))
	if err != nil || !b.IsAbs() || (b.Scheme != "https" && b.Scheme != "http") || b.Host == "" {
		return ""
	}
	return b.ResolveReference(ref).String()
}

func nexusErrorText(code, detail string) string {
	code, detail = strings.TrimSpace(code), strings.TrimSpace(detail)
	switch {
	case code != "" && detail != "":
		return truncate(code+": "+detail, 600)
	default:
		return truncate(code+detail, 600)
	}
}

// HandleNexusEvent records a Nexus job event on the job and its item. It
// returns only when that is stored (or the event is not about a job of
// Flow's); what follows (artifacts, result, transition) runs in the
// background. An error means nothing reliable was stored: Nexus should send
// the event again.
func (s *Service) HandleNexusEvent(ctx context.Context, ev NexusEvent) error {
	if s.nexus == nil {
		return errors.New("nexus is not configured")
	}
	jobID := strings.TrimSpace(ev.Data.JobID)
	if jobID == "" {
		return nil
	}
	j, err := s.store.GetNexusJob(ctx, jobID)
	if errors.Is(err, domain.ErrNotFound) {
		log.Info("nexus event about a job Flow did not submit; ignored", "job", jobID, "type", ev.Type, "webhook_id", ev.WebhookID)
		return nil
	} else if err != nil {
		return err
	}
	if j.WebhookSubscriptionID != "" && j.WebhookSubscriptionID != ev.SubscriptionID {
		log.Warn("nexus event ignored: the job's events come from another subscription", "job", jobID, "type", ev.Type, "webhook_id", ev.WebhookID)
		return nil
	}
	release, err := s.admitJob(j)
	if err != nil {
		// Dropped, not kept: when the server is approved again, Flow asks it.
		log.Warn("nexus event ignored: the job's server is not approved", "job", jobID, "type", ev.Type, "webhook_id", ev.WebhookID)
		return nil
	}
	if j.WebhookSubscriptionID != ev.SubscriptionID {
		// Any of the subscriptions can name any job, so the event only says that
		// there is something to ask the job's own Nexus.
		release()
		if j.Settled {
			return nil
		}
		if err := s.reconcileNexusJob(ctx, j); err != nil && !errors.Is(err, domain.ErrNexusBlocked) {
			return fmt.Errorf("%w: read job %s after an event: %w", domain.ErrRuntimeUnavailable, jobID, err)
		}
		return nil
	}
	defer release()
	updated, err := s.updateNexusJob(ctx, jobID, func(j *domain.NexusJob) { applyNexusEvent(j, ev, s.nexus.webBase(j.NexusURL)) })
	if err != nil {
		return err
	}
	if updated.WorkerRun {
		if domain.NexusJobTerminal(updated.State) && !updated.Settled {
			_, err = s.updateNexusJob(ctx, jobID, func(j *domain.NexusJob) { j.Settled = true })
		}
		return err
	}
	if updated.Settled {
		// Handled already, or replaced by a newer job or left behind by
		// its item: a late event changes nothing else.
		return nil
	}
	if item, err := s.store.GetWorkItem(ctx, updated.WorkItemID); err == nil {
		if _, stale, serr := s.nexusJobStale(ctx, item, updated); serr == nil && !stale {
			s.recordNexusOnItem(ctx, item, updated)
		}
	}
	if updated.ArtifactsKnown || domain.NexusJobTerminal(updated.State) {
		// A stale job is settled there without side effects.
		s.settleNexusJobAsync(ctx, jobID)
	}
	return nil
}

// nexusJobStale reports why the item no longer waits for the job j: it left
// the job's step, or a newer job of the item replaced j. "" means it waits.
func (s *Service) nexusJobStale(ctx context.Context, item *domain.WorkItem, j *domain.NexusJob) (string, bool, error) {
	if item.CurrentStepID != j.WaitStepID {
		return "the item no longer waits for the job", true, nil
	}
	jobs, err := s.store.ListNexusJobsByWorkItem(ctx, j.WorkItemID)
	if err != nil {
		return "", false, err
	}
	for _, other := range jobs {
		if other.Seq > j.Seq {
			return "a newer job of the item replaced it (" + other.JobID + ")", true, nil
		}
	}
	return "", false, nil
}

// applyNexusEvent changes the job record by an event. Events may come out of
// order and more than once: an ended job's state stays.
func applyNexusEvent(j *domain.NexusJob, ev NexusEvent, base string) {
	if w := nexusWebURL(ev.Data.Links, base); w != "" {
		j.WebURL = w
	}
	terminal := domain.NexusJobTerminal(j.State)
	keepBuildResult(j, ev.Data.Commit, ev.Data.SinkReceipt)
	switch ev.Type {
	case NexusEventFinished:
		if !terminal && domain.NexusJobTerminal(ev.Data.State) {
			j.State = ev.Data.State
			j.Error = nexusErrorText(ev.Data.Error, ev.Data.ErrorDetail)
		}
	case NexusEventArtifactsReady:
		j.Build = true
		if !j.ArtifactsKnown {
			j.Artifacts, j.ArtifactsKnown = ev.Data.Artifacts, true
		}
		if !terminal && ev.Data.State != "" && !domain.NexusJobTerminal(ev.Data.State) {
			j.State = ev.Data.State
		}
	default:
		if !terminal && ev.Data.State != "" && !domain.NexusJobTerminal(ev.Data.State) {
			j.State = ev.Data.State
		}
	}
}

// keepBuildResult records the job's commit and sink receipt. A job uploads
// once, so the first of each stays.
func keepBuildResult(j *domain.NexusJob, commit string, r *domain.NexusSinkReceipt) {
	if j.Commit == "" {
		j.Commit = normalizeSHA(commit)
	}
	switch {
	case r == nil:
	case j.SinkReceipt == nil:
		j.SinkReceipt = r
	case *j.SinkReceipt != *r:
		log.Warn("nexus reported another sink receipt for a job; the first one stays", "job", j.JobID, "kept", j.SinkReceipt.Digest, "ignored", r.Digest)
	}
}

// keepAttempt records the first attempt Nexus reports. A later one never replaces
// it: whoever may read the job then may not have been asked about the new one.
func keepAttempt(j *domain.NexusJob, st *domain.NexusJobStatus) {
	if j.Attempt == 0 && st.Attempt > 0 {
		j.Attempt = st.Attempt
	}
}

// applyNexusStatus changes the job record by what Nexus says about the job
// (sync).
func applyNexusStatus(j *domain.NexusJob, st *domain.NexusJobStatus) {
	keepAttempt(j, st)
	j.Build = j.Build || st.Build
	keepBuildResult(j, st.Commit, st.SinkReceipt)
	if !domain.NexusJobTerminal(j.State) || j.State == st.State {
		j.State = st.State
		if domain.NexusJobTerminal(st.State) {
			j.Error = nexusErrorText(st.Error, st.ErrorDetail)
		}
	}
	if !j.ArtifactsKnown && st.ArtifactsCollected {
		j.Artifacts, j.ArtifactsKnown = st.Artifacts, true
	}
}

// --- settling an ended job ---

func (s *Service) settleNexusJobAsync(ctx context.Context, jobID string) {
	ctx = context.WithoutCancel(ctx)
	s.nexus.wg.Add(1)
	go func() {
		defer s.nexus.wg.Done()
		s.runSettle(ctx, jobID, true)
	}()
}

// runSettle settles the job, one run at a time per job: a call during a run
// makes that run go once more. With retry, a failure is tried again after
// each of the retry delays.
func (s *Service) runSettle(ctx context.Context, jobID string, retry bool) error {
	s.nexus.mu.Lock()
	if r, ok := s.nexus.settling[jobID]; ok {
		r.again = true
		s.nexus.mu.Unlock()
		return nil
	}
	run := &settleRun{}
	s.nexus.settling[jobID] = run
	s.nexus.mu.Unlock()
	defer func() {
		s.nexus.mu.Lock()
		delete(s.nexus.settling, jobID)
		s.nexus.mu.Unlock()
	}()

	var err error
	attempt := 0
	for {
		s.nexus.mu.Lock()
		run.again = false
		s.nexus.mu.Unlock()
		err = s.settleNexusJob(ctx, jobID)
		if errors.Is(err, domain.ErrNexusBlocked) {
			log.Warn("nexus job outcome not handled: its server is not approved", "job", jobID)
			return err
		}
		if err != nil && retry && attempt < len(s.nexus.retryDelays) {
			log.Warn("nexus job outcome not handled yet; trying again", "job", jobID, "err", err)
			time.Sleep(s.nexus.retryDelays[attempt])
			attempt++
			continue
		}
		s.nexus.mu.Lock()
		again := run.again
		s.nexus.mu.Unlock()
		if !again {
			break
		}
	}
	if err != nil {
		log.Warn("nexus job outcome not handled; Flow tries again at its next start, or run flow items sync",
			"job", jobID, "err", err)
	}
	return err
}

// settleNexusJob copies the artifacts, posts the result and takes the
// success or failure transition of a job, each at most once. An error leaves
// the rest for a later run.
func (s *Service) settleNexusJob(ctx context.Context, jobID string) error {
	j, err := s.store.GetNexusJob(ctx, jobID)
	if err != nil || j.Settled {
		return err
	}
	if !s.nexusAllowed(j.NexusURL, domain.NexusPurposeJobs) {
		return errNexusBlocked
	}
	// step does one thing that follows from the outcome, and notes it on the job.
	step := func(do func() error, done func(*domain.NexusJob)) error {
		release, err := s.admitJob(j)
		if err != nil {
			return err
		}
		defer release()
		if do != nil {
			if err := do(); err != nil {
				return err
			}
		}
		next, err := s.updateNexusJob(ctx, jobID, done)
		if err == nil {
			j = next
		}
		return err
	}
	if j.WorkerRun {
		// The worker reads the outcome itself.
		if domain.NexusJobTerminal(j.State) {
			_, err = s.updateNexusJob(ctx, jobID, func(j *domain.NexusJob) { j.Settled = true })
		}
		return err
	}
	item, err := s.store.GetWorkItem(ctx, j.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		_, err = s.updateNexusJob(ctx, jobID, func(j *domain.NexusJob) { j.Settled = true })
		return err
	}
	if err != nil {
		return err
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return err
	}
	terminal := domain.NexusJobTerminal(j.State)

	// A job the item no longer waits for has no side effects: no artifact
	// copy, no chat notice, no transition.
	why, stale, err := s.nexusJobStale(ctx, item, j)
	if err != nil {
		return err
	}
	if stale {
		return s.settleStaleNexusJob(ctx, inst, item, j, why)
	}

	// A build that ended without job.artifacts_ready (or before it came):
	// read the list from the job.
	if terminal && j.Build && j.State == domain.NexusJobDone && !j.ArtifactsKnown {
		st, err := s.nexus.getJob(ctx, j)
		if err != nil {
			return fmt.Errorf("read artifacts of %s: %w", jobID, err)
		}
		if err := step(nil, func(j *domain.NexusJob) {
			if !j.ArtifactsKnown {
				j.Artifacts, j.ArtifactsKnown = st.Artifacts, true
			}
		}); err != nil {
			return err
		}
		s.recordNexusOnItem(ctx, item, j)
	}

	if j.ArtifactsKnown && !j.ArtifactsPosted {
		if len(j.Artifacts) > 0 {
			if err := s.postNexusArtifacts(ctx, inst, item, j); err != nil {
				return err
			}
		}
		if err := step(nil, func(j *domain.NexusJob) { j.ArtifactsPosted = true }); err != nil {
			return err
		}
	}
	if !terminal {
		return nil
	}
	if !j.ResultPosted && len(jobRemoteDevices(j.Spec)) > 0 {
		// Nexus released the job's remote devices when it exited.
		s.recordRemoteDeviceRelease(ctx, inst, item.ID, item.InstanceID, j.JobID)
	}
	if !j.ResultPosted {
		if err := step(func() error { return s.postNexusResult(ctx, inst, item, j) }, func(j *domain.NexusJob) { j.ResultPosted = true }); err != nil {
			return err
		}
	}
	if !j.Transitioned {
		if err := step(func() error { return s.takeNexusTransition(ctx, inst, item, j) }, func(j *domain.NexusJob) { j.Transitioned = true }); err != nil {
			return err
		}
	}
	if !j.Settled && (!j.Build || j.State != domain.NexusJobDone || j.ArtifactsKnown) {
		if err := step(nil, func(j *domain.NexusJob) { j.Settled = true }); err != nil {
			return err
		}
	}
	return nil
}

// settleStaleNexusJob settles a job the item no longer waits for, recording
// in the audit log that its outcome was not acted on.
func (s *Service) settleStaleNexusJob(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, j *domain.NexusJob, why string) error {
	terminal := domain.NexusJobTerminal(j.State)
	if terminal && len(jobRemoteDevices(j.Spec)) > 0 {
		s.recordRemoteDeviceRelease(ctx, inst, item.ID, item.InstanceID, j.JobID)
	}
	log.Info("nexus job settlement skipped", "work_item", item.ID, "job", j.JobID, "state", j.State, "why", why)
	if !j.Transitioned {
		key := ""
		if terminal {
			key = j.OnFailure
			if j.State == domain.NexusJobDone {
				key = j.OnSuccess
			}
			s.recordAudit(ctx, inst, domain.AuditEvent{
				Type: domain.AuditEventNexusJobFinished, WorkflowID: item.InstanceID,
				Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "job_id": j.JobID, "state": j.State, "transition_key": key}),
			})
		}
		if key != "" || (!terminal && (j.OnSuccess != "" || j.OnFailure != "")) {
			s.recordAudit(ctx, inst, domain.AuditEvent{
				Type: domain.AuditEventNexusTransitionSkipped, WorkflowID: item.InstanceID,
				Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "job_id": j.JobID, "transition_key": key, "reason": why}),
			})
		}
	}
	_, err := s.updateNexusJob(ctx, j.JobID, func(j *domain.NexusJob) { j.Settled = true })
	return err
}

// nexusPermanent reports whether a transition error will not go away by
// trying again: it is recorded instead.
func nexusPermanent(err error) bool {
	for _, e := range []error{
		domain.ErrInvalidTransition, domain.ErrGuardDenied, domain.ErrInvalidGuard, domain.ErrGateRequiresApproval,
		domain.ErrHookFailed, domain.ErrHandInRefused, domain.ErrChecksNotPassed, domain.ErrCommitNotApproved,
		domain.ErrPermissionDenied, domain.ErrNotFound, domain.ErrValidation, domain.ErrInvalidState, domain.ErrGateSubjectRefused,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// takeNexusTransition takes the job's success or failure transition, if the
// item still waits for the job. A transition that is refused is recorded on
// the item; only an error worth retrying is returned.
func (s *Service) takeNexusTransition(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, j *domain.NexusJob) error {
	key := j.OnFailure
	if j.State == domain.NexusJobDone {
		key = j.OnSuccess
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventNexusJobFinished, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "job_id": j.JobID, "state": j.State, "transition_key": key}),
	})
	if key == "" {
		return nil
	}
	skip := func(why string) {
		log.Info("nexus job transition not taken", "work_item", item.ID, "job", j.JobID, "transition", key, "why", why)
		s.recordAudit(ctx, inst, domain.AuditEvent{
			Type: domain.AuditEventNexusTransitionSkipped, WorkflowID: item.InstanceID,
			Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "job_id": j.JobID, "transition_key": key, "reason": why}),
		})
	}
	if item.CurrentStepID != j.WaitStepID {
		skip("the item no longer waits for the job")
		return nil
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return err
	}
	var trID string
	for _, tr := range tmpl.Transitions {
		if tr.Key == key && tr.FromStepID == j.WaitStepID {
			trID = tr.ID
			break
		}
	}
	if trID == "" {
		skip("no transition with this key leaves the step")
		s.recordHookError(ctx, item, fmt.Errorf("nexus job %s %s: no transition %q leaves the item's step", j.JobID, j.State, key))
		return nil
	}
	_, err = s.TransitionItem(ctx, TransitionRequest{
		WorkItemID: item.ID, TransitionID: trID, ActorAgentID: nexusActor,
		Reason: fmt.Sprintf("Nexus job %s %s", j.JobID, j.State),
	})
	if err == nil {
		return nil
	}
	if !nexusPermanent(err) {
		return err
	}
	skip(err.Error())
	if latest, gerr := s.store.GetWorkItem(ctx, item.ID); gerr == nil {
		item = latest
	}
	s.recordHookError(ctx, item, fmt.Errorf("nexus job %s %s: transition %q: %w", j.JobID, j.State, key, err))
	return nil
}

// --- chat ---

// nexusChannel is where the job's results go: the item's notify channel or
// its Lead's (project) channel; never the worker.
func (s *Service) nexusChannel(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem) string {
	cfg, _ := runtimeConfig(inst)
	return s.workerNotifyChannel(ctx, inst, cfg, item)
}

// nexusJobRef names a job in chat. A channel has readers without access to the
// job, so notices say no more of it than its ID and outcome.
func nexusJobRef(j *domain.NexusJob) string { return "Nexus job " + j.JobID }

func (s *Service) postNexusResult(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, j *domain.NexusJob) error {
	channel := s.nexusChannel(ctx, inst, item)
	if s.chat == nil || channel == "" {
		log.Info("nexus job result not posted (no chat provider or channel)", "work_item", item.ID, "job", j.JobID)
		return nil
	}
	var text string
	switch j.State {
	case domain.NexusJobDone:
		text = fmt.Sprintf("✅ %s for %s is done.", nexusJobRef(j), itemLabel(item))
	case domain.NexusJobCancelled:
		text = fmt.Sprintf("⛔ %s for %s was cancelled.", nexusJobRef(j), itemLabel(item))
	default:
		text = fmt.Sprintf("❌ %s for %s failed.", nexusJobRef(j), itemLabel(item))
	}
	_, err := s.postNotice(ctx, inst, domain.ChatNotice{
		Channel: channel, Content: text, Mentions: notifyMentions(inst, item),
		IdempotencyKey: noticeKey("nexus:"+j.JobID+":result", channel),
	}, map[string]any{"work_item_id": item.ID, "job_id": j.JobID})
	return err
}

// attachableType reports whether a sniffed content type is worth attaching:
// text, images, JSON and PDF. Other files (binaries) get a reference.
func attachableType(ct string) bool {
	ct = strings.ToLower(ct)
	return strings.HasPrefix(ct, "text/") || strings.HasPrefix(ct, "image/") ||
		strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "application/pdf")
}

// apkContentType is the media type of Android packages. Sharkfin keeps the
// type Flow gives for them, which its own sniffing cannot tell from a zip.
const apkContentType = "application/vnd.android.package-archive"

// artifactContentType is the media type of an artifact: sniffed from its
// head, and for a zip or an unknown binary, taken from its file extension
// when that names a type.
func artifactContentType(name string, head []byte) string {
	sniffed := http.DetectContentType(head)
	mt, _, _ := strings.Cut(sniffed, ";")
	if mt != "application/zip" && mt != "application/octet-stream" {
		return sniffed
	}
	ext := strings.ToLower(path.Ext(name))
	if ext == ".apk" {
		return apkContentType
	}
	if byExt := mime.TypeByExtension(ext); byExt != "" {
		if clean, _, err := mime.ParseMediaType(byExt); err == nil && clean != "" {
			return clean
		}
	}
	return sniffed
}

// artifactName is an artifact's name as it can be shown in chat.
func artifactName(name string) string {
	return strings.ReplaceAll(cleanText(name, 200), "`", "'")
}

// postNexusArtifacts publishes the artifacts that the job's artifact policy (see
// domain.NexusArtifactPolicy) takes: whoever wrote the policy decided that the
// readers of the channel may have them. Without a policy nothing is published,
// and of the others the notice only gives the number. Within its size limit, the
// chat service gets each one as an attachment. With the policy's attach_to_work_item, the artifacts
// it takes are also stored as attachments of the work item, from the same
// download. Only a failure to post returns an error.
func (s *Service) postNexusArtifacts(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, j *domain.NexusJob) error {
	channel := s.nexusChannel(ctx, inst, item)
	chatOK := s.chat != nil && channel != ""
	policy := j.ArtifactPolicy
	if policy == nil {
		return nil
	}
	toItem := policy.AttachToWorkItem && s.media != nil
	if !chatOK && !toItem {
		log.Info("nexus artifacts not posted (no chat provider or channel)", "work_item", item.ID, "job", j.JobID)
		return nil
	}
	var limit int64
	maxN := 0
	att, ok := s.chat.(domain.ChatAttachments)
	if chatOK && ok {
		if mc, err := att.MediaConfig(ctx); err != nil {
			log.Warn("chat media config not read; artifacts are posted as references", "err", err)
		} else if mc.Enabled {
			limit, maxN = mc.MaxUploadBytes, mc.MaxAttachments
			if maxN <= 0 || maxN > 10 {
				maxN = 10
			}
		}
	}
	if policy.MaxBytes > 0 && policy.MaxBytes < limit {
		limit = policy.MaxBytes
	}
	itemLimit := int64(0)
	var have []*domain.WorkItemAttachment
	if toItem {
		itemLimit = s.media.MaxUploadBytes
		if policy.MaxBytes > 0 && policy.MaxBytes < itemLimit {
			itemLimit = policy.MaxBytes
		}
		var err error
		if have, err = s.store.ListWorkItemAttachments(ctx, item.ID); err != nil {
			log.Warn("work item attachments not read; nexus artifacts are not attached to it", "work_item", item.ID, "err", err)
			toItem = false
		}
	}
	// With only globs to opt in, an artifact no glob matches is never
	// attached, so it is not downloaded either.
	globsOnly := !policy.IncludesDefaults() && len(policy.AllowTypes) == 0
	var ids, lines []string
	others := 0
	for _, a := range j.Artifacts {
		taken := !globsOnly || policy.MatchesAttach(a.Name)
		cp := nexusArtifactCopy{jobID: j.JobID, nexusURL: j.NexusURL, artifact: a, policy: policy}
		if chatOK && limit > 0 && len(ids) < maxN && a.Bytes <= limit && taken {
			cp.att, cp.channel = att, channel
		}
		if toItem && a.Bytes <= itemLimit && taken && !hasNexusAttachment(have, j.JobID, a) {
			cp.item = item
		}
		if cp.att != nil || cp.item != nil {
			res := s.copyNexusArtifact(ctx, cp)
			if res.itemAttachment != nil {
				have = append(have, res.itemAttachment)
			}
			if res.itemAttachment != nil || res.chatID != "" {
				line := "- `" + artifactName(a.Name) + "`"
				if res.itemAttachment != nil {
					line += " (on the work item)"
				}
				if res.chatID != "" {
					ids = append(ids, res.chatID)
					line += " (attached)"
				}
				lines = append(lines, line)
				continue
			}
		}
		others++
	}
	// A revoked server ends its downloads; that is no reason to leave them out.
	release, err := s.admitJob(j)
	if err != nil {
		return err
	}
	defer release()
	if !chatOK {
		return nil
	}
	text := fmt.Sprintf("📦 Artifacts of %s for %s", nexusJobRef(j), itemLabel(item))
	if len(lines) > 0 {
		text += ":\n" + strings.Join(lines, "\n")
	}
	if others > 0 {
		text += fmt.Sprintf("\n%d not attached. With access to the job: `flow jobs artifacts %s --item %s -o DIR`", others, j.JobID, item.ID)
	}
	_, err = s.postNotice(ctx, inst, domain.ChatNotice{
		Channel: channel, Content: text, AttachmentIDs: ids,
		IdempotencyKey: noticeKey("nexus:"+j.JobID+":artifacts", channel),
	}, map[string]any{"work_item_id": item.ID, "job_id": j.JobID})
	return err
}

// nexusAttachmentCreator is the created_by of the work item attachments of
// a Nexus job's artifacts.
func nexusAttachmentCreator(jobID string) string { return "nexus:" + jobID }

// hasNexusAttachment reports whether the artifact was already attached to
// the work item (a settle that is run again).
func hasNexusAttachment(have []*domain.WorkItemAttachment, jobID string, a domain.NexusArtifact) bool {
	for _, h := range have {
		if h.Source == domain.AttachmentSourceNexus && h.CreatedBy == nexusAttachmentCreator(jobID) &&
			h.Filename == cleanFilename(a.Name) && h.SizeBytes == a.Bytes {
			return true
		}
	}
	return false
}

// nexusArtifactCopy is where one artifact goes: to chat when att is set, to
// the work item when item is set.
type nexusArtifactCopy struct {
	jobID    string
	nexusURL string
	artifact domain.NexusArtifact
	policy   *domain.NexusArtifactPolicy
	att      domain.ChatAttachments
	channel  string
	item     *domain.WorkItem
}

type nexusArtifactCopyResult struct {
	chatID         string
	why            string
	itemAttachment *domain.WorkItemAttachment
}

// copyNexusArtifact streams one artifact from Nexus to the work item and to chat, as
// far as the policy takes it. Flow keeps no copy of its own: each destination gets the
// end of the file only once its size and sha256 are right (see verifiedReader), so
// that a bad copy is never completed there. It returns the chat attachment ID or why
// it was not attached, and the work item attachment.
func (s *Service) copyNexusArtifact(ctx context.Context, cp nexusArtifactCopy) nexusArtifactCopyResult {
	ctx, cancel := context.WithTimeout(ctx, nexusArtifactTimeout)
	defer cancel()
	var res nexusArtifactCopyResult
	failed := func(msg string, err error) nexusArtifactCopyResult {
		log.Warn(msg, "job", cp.jobID, "artifact", cp.artifact.Name, "err", err)
		switch {
		case errors.Is(err, errArtifactMismatch):
			res.why = "copy did not match its sha256"
		case errors.Is(err, domain.ErrNotFound):
			res.why = "no longer in Nexus"
		default:
			res.why = "copy failed"
		}
		return res
	}
	src, err := s.openNexusArtifact(ctx, cp)
	if err != nil {
		return failed("nexus artifact not copied", err)
	}
	defer func() { src.close() }()
	// The defaults go by the sniffed content alone, so that a binary is
	// not attached for its file name.
	if !cp.policy.MatchesAttach(cp.artifact.Name) && !cp.policy.MatchesAllowTypes(src.contentType) &&
		(!cp.policy.IncludesDefaults() || !attachableType(http.DetectContentType(src.head))) {
		return res
	}
	if cp.item != nil {
		wa, err := s.AddAttachment(ctx, AddAttachmentRequest{
			WorkItemID: cp.item.ID, Filename: cp.artifact.Name, ContentType: src.contentType, Body: src, Size: cp.artifact.Bytes,
			CreatedBy: nexusAttachmentCreator(cp.jobID), Source: domain.AttachmentSourceNexus,
		})
		switch {
		case err == nil:
			res.itemAttachment = wa
		case cp.att == nil || errors.Is(err, errArtifactMismatch):
			return failed("nexus artifact not attached to the work item", err)
		default:
			log.Warn("nexus artifact not attached to the work item", "job", cp.jobID, "artifact", cp.artifact.Name, "work_item", cp.item.ID, "err", err)
		}
	}
	if cp.att == nil {
		return res
	}
	body := io.Reader(src)
	switch {
	case res.itemAttachment != nil:
		// The stored copy was checked. src stays open: it keeps the server admitted.
		stored, err := s.media.Store.Open(ctx, res.itemAttachment.StorageKey)
		if err != nil {
			return failed("nexus artifact not uploaded to chat", err)
		}
		defer stored.Close()
		body = stored
	case cp.item != nil:
		// The work item took some of the stream.
		src.close()
		if src, err = s.openNexusArtifact(ctx, cp); err != nil {
			src = &nexusArtifactStream{}
			return failed("nexus artifact not uploaded to chat", err)
		}
		body = src
	}
	id, err := cp.att.UploadAttachment(ctx, cp.channel, path.Base(cp.artifact.Name), src.contentType, body, cp.artifact.Bytes)
	if err != nil {
		return failed("nexus artifact not uploaded to chat", err)
	}
	res.chatID = id
	return res
}

// nexusArtifactStream reads an artifact from its Nexus, which may be blocked until the
// end of the file is reached. From then on it stays admitted until close.
type nexusArtifactStream struct {
	io.Reader
	head        []byte
	contentType string

	// An HTTP client may still read a request's body after the server answered, so
	// close can run at the same time as Read.
	mu      sync.Mutex
	closed  bool
	closers []func()
}

func (a *nexusArtifactStream) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for _, c := range a.closers {
		c()
	}
	a.closers = nil
}

// onClose has close call f. If the stream is closed already, it calls f and returns
// an error.
func (a *nexusArtifactStream) onClose(f func()) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		f()
		return fs.ErrClosed
	}
	a.closers = append(a.closers, f)
	return nil
}

func (s *Service) openNexusArtifact(ctx context.Context, cp nexusArtifactCopy) (*nexusArtifactStream, error) {
	client, err := s.nexus.clientFor(cp.nexusURL)
	if err != nil {
		return nil, err
	}
	rc, err := client.OpenArtifact(ctx, cp.jobID, cp.artifact.Name)
	if err != nil {
		return nil, err
	}
	a := &nexusArtifactStream{closers: []func(){func() { _ = rc.Close() }}}
	checked := newVerifiedReader(rc, cp.artifact.Bytes, cp.artifact.SHA256, func() error {
		release, err := s.admitJob(&domain.NexusJob{NexusURL: cp.nexusURL})
		if err != nil {
			return err
		}
		return a.onClose(release)
	})
	br := bufio.NewReaderSize(checked, 512)
	if a.head, err = br.Peek(512); err != nil && !errors.Is(err, io.EOF) {
		a.close()
		return nil, err
	}
	// The buffer is used again once br is read.
	a.head = bytes.Clone(a.head)
	a.Reader, a.contentType = br, artifactContentType(cp.artifact.Name, a.head)
	return a, nil
}

// --- start and sync ---

// StartNexus runs once when Flow starts: it asks Nexus to send again what
// Flow missed after the last stored event, and settles the jobs whose
// outcome was not handled. Failures are logged; Flow runs on.
func (s *Service) StartNexus(ctx context.Context) {
	if s.nexus == nil {
		return
	}
	s.nexus.mu.Lock()
	s.nexus.baseCtx = ctx
	s.nexus.mu.Unlock()
	s.replayNexusWebhooks(ctx)
	if n := s.nexusSettings(); n != nil {
		// Events that came while a server was blocked are gone for good.
		s.ReconcileNexusJobs(ctx, n.JobURLs())
	}
	if n := s.nexusSettings(); n == nil || len(n.JobURLs()) > 0 {
		s.nexus.wg.Go(func() { s.logUnmappedInstances(ctx) })
	}
	s.nexus.wg.Add(1)
	go func() {
		defer s.nexus.wg.Done()
		jobs, err := s.store.ListUnsettledNexusJobs(ctx)
		if err != nil {
			log.Warn("nexus jobs not settled at start", "err", err)
			return
		}
		for _, j := range jobs {
			if domain.NexusJobTerminal(j.State) || j.ArtifactsKnown {
				s.settleNexusJobAsync(ctx, j.JobID)
			}
			if j.State == domain.NexusJobWaitingDevice {
				s.retryNexusDeviceJob(j.JobID)
			}
		}
	}()
}

// replayNexusWebhooks asks for a replay of every subscription, each after its
// own last stored event. The last events are read before it returns, so that a
// delivery arriving meanwhile cannot hide the ones missed before it. The
// requests run side by side: a node that is down does not delay the others.
func (s *Service) replayNexusWebhooks(ctx context.Context) {
	subs := s.subscriptions()
	if len(subs) == 0 {
		return
	}
	if n, err := s.store.CountNexusJobs(ctx); err != nil {
		log.Warn("nexus replay not asked", "err", err)
		return
	} else if n == 0 {
		return
	}
	for _, sub := range subs {
		after, err := s.store.LastNexusWebhookEvent(ctx, sub)
		if err != nil {
			log.Warn("nexus replay not asked", "subscription", sub, "err", err)
			continue
		}
		s.nexus.wg.Go(func() {
			queued, err := s.nexus.client.ReplayWebhook(ctx, sub, after)
			if err != nil {
				log.Warn("nexus replay failed; missed events come with flow items sync", "subscription", sub, "err", err)
				return
			}
			log.Info("nexus replay asked", "subscription", sub, "after", after, "queued", queued)
		})
	}
}

// HasNexusJobs reports whether Flow submitted a Nexus job for the item.
func (s *Service) HasNexusJobs(ctx context.Context, workItemID string) (bool, error) {
	jobs, err := s.store.ListNexusJobsByWorkItem(ctx, workItemID)
	return len(jobs) > 0, err
}

// SyncNexusJobs repairs an item's Nexus jobs by hand: it submits again a job
// that failed to submit, reads every unsettled job once from Nexus and
// handles the outcome of the ended ones. It returns the item, whether it
// moved, and its jobs.
func (s *Service) SyncNexusJobs(ctx context.Context, workItemID string) (*domain.WorkItem, bool, []*domain.NexusJob, error) {
	if s.nexus == nil {
		return nil, false, nil, fmt.Errorf("%w: nexus is not configured", domain.ErrRuntimeUnavailable)
	}
	item, err := s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return nil, false, nil, err
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return nil, false, nil, err
	}
	step := item.CurrentStepID
	jobs, err := s.store.ListNexusJobsByWorkItem(ctx, workItemID)
	if err != nil {
		return nil, false, nil, err
	}
	maxSeq := 0
	for _, j := range jobs {
		maxSeq = max(maxSeq, j.Seq)
	}
	// Only the item's latest job is submitted again; older ones that never
	// reached Nexus were replaced by it.
	s.settleSupersededNexusJobs(ctx, jobs, maxSeq)
	var errs []error
	for _, j := range jobs {
		if j.Settled {
			continue
		}
		if item.CurrentStepID != j.WaitStepID {
			// The item moved on: the job is not submitted again and its
			// state is not copied to the item; it is settled without
			// side effects.
			if err := s.runSettle(context.WithoutCancel(ctx), j.JobID, false); err != nil {
				errs = append(errs, syncError(j.JobID, err))
			}
			continue
		}
		if nexusJobUnsubmitted(j.State) {
			if len(j.Spec) == 0 {
				errs = append(errs, fmt.Errorf("%s: %s", j.JobID, nexusSubmitHint(item, j)))
				continue
			}
			s.sendNexusJob(ctx, inst, item, j)
			continue
		}
		st, err := s.nexus.getJob(ctx, j)
		if err != nil {
			errs = append(errs, syncError(j.JobID, err))
			continue
		}
		release, err := s.admitJob(j)
		if err != nil {
			errs = append(errs, syncError(j.JobID, err))
			continue
		}
		updated, err := s.updateNexusJob(ctx, j.JobID, func(j *domain.NexusJob) { applyNexusStatus(j, st) })
		release()
		if err != nil {
			errs = append(errs, syncError(j.JobID, err))
			continue
		}
		s.recordNexusOnItem(ctx, item, updated)
		if updated.ArtifactsKnown || domain.NexusJobTerminal(updated.State) {
			// A caller that goes away must not stop a settle half way (an
			// artifact copy is bounded by nexusArtifactTimeout).
			if err := s.runSettle(context.WithoutCancel(ctx), j.JobID, false); err != nil {
				errs = append(errs, syncError(j.JobID, err))
			}
		}
	}
	item, err = s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return nil, false, nil, err
	}
	jobs, err = s.store.ListNexusJobsByWorkItem(ctx, workItemID)
	if err != nil {
		return nil, false, nil, err
	}
	return item, item.CurrentStepID != step, jobs, errors.Join(errs...)
}

// syncError is what whoever syncs an item learns about a job that failed to.
func syncError(jobID string, err error) error {
	log.Warn("nexus job not synced", "job", jobID, "err", err)
	return fmt.Errorf("%s: %s", jobID, publicJobError(err))
}
