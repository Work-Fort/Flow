// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"path"
	"strings"
	"time"
)

// Nexus job states Flow records besides the ones Nexus reports (pending,
// installing, running, paused, collecting, restoring, done, failed, cancelled).
const (
	// NexusJobSubmitting: the job is recorded and its submit has not been
	// confirmed yet.
	NexusJobSubmitting = "submitting"
	// NexusJobSubmitFailed: Nexus refused the job or could not be reached.
	// `flow items sync` submits it again under the same ID.
	NexusJobSubmitFailed = "submit_failed"
	// NexusJobWaitingDevice: Nexus answered 409 because the job's remote
	// device is leased to someone else. Flow submits the job again by
	// itself, with a growing delay, while the item waits in its step.
	NexusJobWaitingDevice = "waiting_for_device"
	NexusJobDone          = "done"
	NexusJobFailed        = "failed"
	NexusJobCancelled     = "cancelled"
)

// Nexus labels Flow sets on every job it submits and every worker VM it creates.
const (
	NexusLabelItem     = "flow.item"
	NexusLabelInstance = "flow.instance"
)

// Audit events of the Nexus integration.
const (
	AuditEventNexusJobSubmitted       AuditEventType = "nexus_job_submitted"
	AuditEventNexusJobSubmitFailed    AuditEventType = "nexus_job_submit_failed"
	AuditEventNexusJobFinished        AuditEventType = "nexus_job_finished"
	AuditEventNexusJobCancelRequested AuditEventType = "nexus_job_cancel_requested"
	AuditEventNexusTransitionSkipped  AuditEventType = "nexus_transition_skipped"
)

// NexusJobTerminal reports whether state is one a Nexus job ends in.
func NexusJobTerminal(state string) bool {
	return state == NexusJobDone || state == NexusJobFailed || state == NexusJobCancelled
}

// NexusArtifact is one file a Nexus build job kept.
type NexusArtifact struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// UnmarshalJSON accepts bytes as a number and as a string: Nexus sends
// ProtoJSON, which writes 64-bit integers as strings.
func (a *NexusArtifact) UnmarshalJSON(data []byte) error {
	type plain NexusArtifact
	raw := struct {
		*plain
		Bytes json.Number `json:"bytes"`
	}{plain: (*plain)(a)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	a.Bytes = 0
	if raw.Bytes == "" {
		return nil
	}
	n, err := raw.Bytes.Int64()
	if err != nil {
		return fmt.Errorf("artifact bytes: %w", err)
	}
	a.Bytes = n
	return nil
}

// NexusSinkReceipt is what a job's output sink returned for the uploaded
// outputs (Proto workfort.nexus.v1.OutputSinkReceipt).
type NexusSinkReceipt struct {
	Type   string `json:"type"`
	Ref    string `json:"ref"`
	Digest string `json:"digest"`
}

// NexusArtifactPolicy says which artifacts of a Nexus build job Flow attaches
// to chat. Artifacts it does not attach are posted as a reference.
type NexusArtifactPolicy struct {
	// Attach are path.Match globs that opt artifacts in whatever their type.
	// A glob with a "/" matches the artifact's full name, others its base
	// name.
	Attach []string `json:"attach,omitempty"`
	// AllowTypes are media types to attach: exact ("application/pdf") or a
	// prefix ("application/*"), case-insensitive.
	AllowTypes []string `json:"allow_types,omitempty"`
	// MaxBytes, when above 0, lowers the chat service's upload limit.
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// IncludeDefaults also attaches the default types (text, images, JSON,
	// PDF). Unset, it is true when Attach and AllowTypes are both empty and
	// false otherwise.
	IncludeDefaults *bool `json:"include_defaults,omitempty"`
	// AttachToWorkItem also stores the artifacts the policy takes as
	// attachments of the work item (source "nexus"), from the same download
	// as the chat upload, so they play from Flow's /media URLs.
	AttachToWorkItem bool `json:"attach_to_work_item,omitempty"`
}

// Validate reports a policy that cannot be applied.
func (p *NexusArtifactPolicy) Validate() error {
	if p == nil {
		return nil
	}
	for _, g := range p.Attach {
		if strings.TrimSpace(g) == "" {
			return errors.New("artifacts.attach: empty glob")
		}
		if _, err := path.Match(g, ""); err != nil {
			return fmt.Errorf("artifacts.attach: bad glob %q: %w", g, err)
		}
	}
	for _, t := range p.AllowTypes {
		if err := validateAllowType(t); err != nil {
			return err
		}
	}
	if p.MaxBytes < 0 {
		return fmt.Errorf("artifacts.max_bytes: %d is negative", p.MaxBytes)
	}
	return nil
}

func validateAllowType(t string) error {
	t = strings.TrimSpace(t)
	if t == "" {
		return errors.New("artifacts.allow_types: empty type")
	}
	if prefix, ok := strings.CutSuffix(t, "/*"); ok {
		if prefix == "" || strings.ContainsAny(prefix, "/*;") {
			return fmt.Errorf("artifacts.allow_types: bad type %q", t)
		}
		if _, _, err := mime.ParseMediaType(prefix + "/x"); err != nil {
			return fmt.Errorf("artifacts.allow_types: bad type %q: %w", t, err)
		}
		return nil
	}
	mt, params, err := mime.ParseMediaType(t)
	if err != nil || !strings.Contains(mt, "/") || strings.Contains(mt, "*") || len(params) > 0 {
		return fmt.Errorf("artifacts.allow_types: bad type %q", t)
	}
	return nil
}

// IncludesDefaults reports whether the default types are attached.
func (p *NexusArtifactPolicy) IncludesDefaults() bool {
	if p == nil {
		return true
	}
	if p.IncludeDefaults != nil {
		return *p.IncludeDefaults
	}
	return len(p.Attach) == 0 && len(p.AllowTypes) == 0
}

// MatchesAttach reports whether an Attach glob matches the artifact name.
func (p *NexusArtifactPolicy) MatchesAttach(name string) bool {
	if p == nil {
		return false
	}
	base := path.Base(name)
	for _, g := range p.Attach {
		target := base
		if strings.Contains(g, "/") {
			target = name
		}
		if ok, _ := path.Match(g, target); ok {
			return true
		}
	}
	return false
}

// MatchesAllowTypes reports whether the media type ct (parameters ignored)
// is in AllowTypes.
func (p *NexusArtifactPolicy) MatchesAllowTypes(ct string) bool {
	if p == nil {
		return false
	}
	mt, _, _ := strings.Cut(ct, ";")
	mt = strings.ToLower(strings.TrimSpace(mt))
	for _, t := range p.AllowTypes {
		t = strings.ToLower(strings.TrimSpace(t))
		if prefix, ok := strings.CutSuffix(t, "*"); ok && strings.HasSuffix(prefix, "/") {
			if strings.HasPrefix(mt, prefix) {
				return true
			}
		} else if mt == t {
			return true
		}
	}
	return false
}

// NexusJob is a Nexus job Flow submitted for a work item, and how far Flow
// got with its outcome.
type NexusJob struct {
	JobID      string `json:"job_id"`
	WorkItemID string `json:"work_item_id"`
	InstanceID string `json:"instance_id"`
	// Seq numbers the item's jobs from 1; the job ID is flow-<item>-<seq>.
	Seq int `json:"seq"`
	// WaitStepID is the step the item waits in while the job runs. The
	// success or failure transition is only taken from there.
	WaitStepID string `json:"wait_step_id"`
	// OnSuccess and OnFailure are transition keys; empty takes none.
	OnSuccess string `json:"on_success,omitempty"`
	OnFailure string `json:"on_failure,omitempty"`
	// Build: the job has a build block, so a finished job has artifacts.
	Build bool `json:"build"`
	// ArtifactPolicy is the hook's (or the instance's) artifact attach
	// policy as resolved at submit time; nil uses the defaults.
	ArtifactPolicy *NexusArtifactPolicy `json:"artifact_policy,omitempty"`
	// Owner and OwnerKind ("user" or "agent") name the principal who caused a
	// job with an output sink, as sent to Nexus. They never change; both are
	// empty for other jobs and refused ones.
	Owner     string `json:"owner,omitempty"`
	OwnerKind string `json:"owner_kind,omitempty"`
	// WorkerRun: the item's own worker asked for the job (flow jobs run). Such
	// a job never moves the item, changes its fields or posts to chat.
	WorkerRun bool `json:"worker_run,omitempty"`
	// Profile is the Nexus profile a worker's job runs with.
	Profile string `json:"profile,omitempty"`
	// NexusURL is the Nexus the job was submitted to, one of the settings'
	// job destinations at that time. It never changes, also when the default
	// one does. Empty: the job was refused before it had one.
	NexusURL string `json:"nexus_url,omitempty"`
	// HiveProjectID is the Hive project that the job was submitted for, taken
	// from Flow's protected record of the instance's project. It never changes,
	// also when the instance moves. Empty: the instance had no project, or the
	// job is from before Flow recorded it; nobody can read its details then.
	HiveProjectID string `json:"-"`
	// Attempt is the first attempt of the job that Nexus reported, or 0 while
	// none is known. Once set, it never changes.
	Attempt int `json:"-"`
	// IdempotencyKey is the caller's key of the request for a worker's job,
	// unique per item unless empty. RequestHash tells whether a request that
	// repeats the key asks for the same job. Neither changes.
	IdempotencyKey string `json:"-"`
	RequestHash    string `json:"-"`
	// SpawnAttemptID is the attempt of the worker that asked for the job; only
	// that one may cancel it. It never changes. Empty: not a worker's job, or
	// one from before Flow recorded it.
	SpawnAttemptID string `json:"-"`
	// WebhookSubscriptionID is the subscription (wh_...) that the job's events come
	// from. Once set, it never changes, and events of another one don't count.
	// Empty while Flow doesn't know it.
	WebhookSubscriptionID string `json:"-"`
	// Spec is the job document as submitted.
	Spec  json.RawMessage `json:"-"`
	State string          `json:"state"`
	Error string          `json:"error,omitempty"`
	// WebURL is the job's page in Nexus, when Nexus has a public URL.
	WebURL string `json:"web_url,omitempty"`
	// Artifacts is the job's artifact list once ArtifactsKnown.
	Artifacts      []NexusArtifact `json:"artifacts,omitempty"`
	ArtifactsKnown bool            `json:"artifacts_known"`
	// Commit is the commit a build job built, once Nexus reported it.
	Commit string `json:"commit,omitempty"`
	// SinkReceipt is the receipt of the job's output sink. The first one
	// stays.
	SinkReceipt *NexusSinkReceipt `json:"sink_receipt,omitempty"`
	// ArtifactsPosted, ResultPosted and Transitioned record what Flow did
	// with the outcome, so that a restart does each at most once.
	ArtifactsPosted bool `json:"artifacts_posted"`
	ResultPosted    bool `json:"result_posted"`
	Transitioned    bool `json:"transitioned"`
	// Settled: nothing is left to do for the job.
	Settled   bool      `json:"settled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NexusStore keeps the Nexus jobs Flow submitted and the webhook events it
// received.
type NexusStore interface {
	// CreateNexusJob returns ErrAlreadyExists when the job ID is taken.
	CreateNexusJob(ctx context.Context, j *NexusJob) error
	// GetNexusJob returns ErrNotFound when there is no such job.
	GetNexusJob(ctx context.Context, jobID string) (*NexusJob, error)
	UpdateNexusJob(ctx context.Context, j *NexusJob) error
	// ListNexusJobsByWorkItem returns the jobs of the item's transitions,
	// oldest first, without those its worker asked for.
	ListNexusJobsByWorkItem(ctx context.Context, workItemID string) ([]*NexusJob, error)
	// ListWorkerNexusJobs returns the jobs the item's worker asked for
	// (WorkerRun), oldest first.
	ListWorkerNexusJobs(ctx context.Context, workItemID string) ([]*NexusJob, error)
	// GetWorkerNexusJobByKey returns the worker job of the item that was asked
	// for with this idempotency key, or ErrNotFound.
	GetWorkerNexusJobByKey(ctx context.Context, workItemID, key string) (*NexusJob, error)
	// NextNexusJobSeq returns the number after the item's highest one, over
	// the jobs of both kinds.
	NextNexusJobSeq(ctx context.Context, workItemID string) (int, error)
	// ListUnsettledNexusJobs returns the jobs that are not settled.
	ListUnsettledNexusJobs(ctx context.Context) ([]*NexusJob, error)
	// CountNexusJobs counts every job Flow submitted.
	CountNexusJobs(ctx context.Context) (int, error)

	// RecordNexusWebhookEvent stores a received webhook-id of a
	// subscription. Storing one twice is not an error.
	RecordNexusWebhookEvent(ctx context.Context, subscriptionID, webhookID, eventType string) error
	// HasNexusWebhookEvent reports whether the webhook-id was stored.
	HasNexusWebhookEvent(ctx context.Context, subscriptionID, webhookID string) (bool, error)
	// LastNexusWebhookEvent returns the subscription's highest stored
	// webhook-id, or "" when none is.
	LastNexusWebhookEvent(ctx context.Context, subscriptionID string) (string, error)
}

// NexusJobStatus is what Nexus says about a job.
type NexusJobStatus struct {
	ID          string
	State       string
	Error       string
	ErrorDetail string
	// Build: the job has a build block.
	Build bool
	// Artifacts are the build's kept files once ArtifactsCollected.
	Artifacts          []NexusArtifact
	ArtifactsCollected bool
	ArtifactsRemoved   bool
	// Commit is the commit a build job built, once known.
	Commit string
	// SinkReceipt is set once the job's output sink took its outputs.
	SinkReceipt *NexusSinkReceipt
	// HiveProjectID is the project Nexus verified at submit, or empty.
	HiveProjectID string
	// Attempt is the job's current attempt, from 1; 0 is unknown.
	Attempt int
}

// NexusJobSummary is all that a reader of a work item sees of its Nexus jobs:
// progress and outcome. It is an allowlist; details need access to the job
// itself (DelegatedNexusJobs).
type NexusJobSummary struct {
	JobID      string    `json:"job_id"`
	WorkItemID string    `json:"work_item_id"`
	State      string    `json:"state"`
	Ended      bool      `json:"ended"`
	Succeeded  bool      `json:"succeeded"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Summary returns the part of j that a reader of its work item may see.
func (j *NexusJob) Summary() NexusJobSummary {
	return NexusJobSummary{
		JobID: j.JobID, WorkItemID: j.WorkItemID, State: j.State,
		Ended: NexusJobTerminal(j.State) || j.State == NexusJobSubmitFailed, Succeeded: j.State == NexusJobDone,
		CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
	}
}

// JobViewer is the verified principal that a job is read for: a person by the
// issuer and subject of their token, or an agent by its Hive ID.
type JobViewer struct {
	Agent   bool
	Issuer  string
	Subject string
}

// DelegatedJobRead names who reads which job. All fields but the viewer come
// from Flow's own record of the job.
type DelegatedJobRead struct {
	Viewer        JobViewer
	JobID         string
	Attempt       int
	HiveProjectID string
	WorkItemID    string
	InstanceID    string
}

// NexusArtifactLink is a short-lived link to one artifact in its storage. The
// URL works like a credential: never log or store it.
type NexusArtifactLink struct {
	Name      string
	SHA256    string
	Bytes     int64
	URL       string
	ExpiresAt time.Time
}

// DelegatedNexusJobs reads a job for a viewer. Nexus decides, on every call,
// whether the viewer may; Flow's own access to the job never counts. A refusal
// is ErrPermissionDenied, also when Nexus is too old to have these calls.
// Everything else that goes wrong is ErrRuntimeUnavailable. There is no other
// way to read a job for somebody.
type DelegatedNexusJobs interface {
	// ReadJobFor returns the job as Nexus shows it to the viewer (ProtoJSON of
	// workfort.nexus.v1.Job).
	ReadJobFor(ctx context.Context, r DelegatedJobRead) (json.RawMessage, error)
	// StepLogFor returns the last tail lines (0: the whole log up to Nexus's
	// cap) of a job step's log. step is a step's name, its number from 1, or
	// "last".
	StepLogFor(ctx context.Context, r DelegatedJobRead, step string, tail int) (*NexusStepLog, error)
	// ArtifactLinkFor returns a new link to the artifact called name.
	ArtifactLinkFor(ctx context.Context, r DelegatedJobRead, name string) (*NexusArtifactLink, error)
}

// NexusStepLog is a job step's log, or the end of it.
type NexusStepLog struct {
	Text string `json:"text"`
	// Truncated: the step logged more than Text.
	Truncated bool `json:"truncated"`
}

// NexusJobs is the part of the Nexus job API Flow uses.
type NexusJobs interface {
	// SubmitJob queues the job document spec. A job with the same ID
	// returns ErrAlreadyExists.
	SubmitJob(ctx context.Context, spec json.RawMessage) (*NexusJobStatus, error)
	// GetJob returns ErrNotFound when Nexus has no such job.
	GetJob(ctx context.Context, jobID string) (*NexusJobStatus, error)
	// CancelJob cancels a job and returns it as it is then: a pending one is
	// cancelled at once, a running one ends as cancelled once Nexus has stopped
	// it. It returns ErrAlreadyExists when the job has ended already, and
	// ErrNotFound when Nexus has no such job.
	CancelJob(ctx context.Context, jobID string) (*NexusJobStatus, error)
	// JobRemoteDevices returns the remote devices leased to a job.
	JobRemoteDevices(ctx context.Context, jobID string) ([]RemoteDeviceLease, error)
	// OpenArtifact streams one artifact of a build job.
	OpenArtifact(ctx context.Context, jobID, name string) (io.ReadCloser, error)
	// ReplayWebhook asks Nexus to send again every kept event of the
	// subscription after the webhook-id after ("" for all of them), and
	// returns how many it queued.
	ReplayWebhook(ctx context.Context, subscriptionID, after string) (int, error)
}

// NexusJobsRouter is implemented by a NexusJobs client that can call more than
// one Nexus.
type NexusJobsRouter interface {
	// ForURL returns the client of the Nexus at baseURL, or the default one
	// when it is empty. It returns ErrValidation for a URL that the daemon's
	// configuration does not list. It checks no scope: it is for reading or
	// cancelling a stored job where it was submitted, never for submitting one.
	ForURL(baseURL string) (NexusJobs, error)
	// ForURLFor is ForURL for a job of the given instance and its project
	// (empty: none). baseURL may come from an instance's or a template's config,
	// and Flow submits with its own credentials, so a Nexus other than the
	// default one only takes jobs of the projects and instances that the
	// daemon's configuration names for it; others get ErrPermissionDenied.
	ForURLFor(baseURL, projectID, instanceID string) (NexusJobs, error)
}

// NormalizeNexusURL returns the form in which Nexus base URLs are compared and
// stored: the canonical one, or without surrounding space and trailing slashes if
// u is no valid origin.
func NormalizeNexusURL(u string) string {
	u = strings.TrimSpace(u)
	if c, ok := CanonicalNexusURL(u); ok {
		return c
	}
	return strings.TrimRight(u, "/")
}

// NexusWebBase is implemented by a NexusJobs client that knows the Nexus URL
// it calls. Job links in Nexus events are relative when Nexus has no public
// URL set; Flow resolves them against this URL.
type NexusWebBase interface {
	WebBaseURL() string
}

// ChatMediaConfig is what the chat service accepts as attachments.
type ChatMediaConfig struct {
	Enabled        bool
	MaxUploadBytes int64
	MaxAttachments int
}

// ChatAttachments is implemented by a ChatProvider that can attach files to
// a notice (ChatNotice.AttachmentIDs).
type ChatAttachments interface {
	MediaConfig(ctx context.Context) (*ChatMediaConfig, error)
	// UploadAttachment stores size bytes of r as a pending attachment in
	// channel and returns its ID.
	UploadAttachment(ctx context.Context, channel, filename, contentType string, r io.Reader, size int64) (string, error)
}
