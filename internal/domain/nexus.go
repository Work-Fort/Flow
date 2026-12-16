// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"io"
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
	NexusJobDone         = "done"
	NexusJobFailed       = "failed"
	NexusJobCancelled    = "cancelled"
)

// Nexus job labels Flow sets on every job it submits.
const (
	NexusLabelItem     = "flow.item"
	NexusLabelInstance = "flow.instance"
)

// Audit events of the Nexus integration.
const (
	AuditEventNexusJobSubmitted      AuditEventType = "nexus_job_submitted"
	AuditEventNexusJobSubmitFailed   AuditEventType = "nexus_job_submit_failed"
	AuditEventNexusJobFinished       AuditEventType = "nexus_job_finished"
	AuditEventNexusTransitionSkipped AuditEventType = "nexus_transition_skipped"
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
	// Spec is the job document as submitted.
	Spec  json.RawMessage `json:"-"`
	State string          `json:"state"`
	Error string          `json:"error,omitempty"`
	// WebURL is the job's page in Nexus, when Nexus has a public URL.
	WebURL string `json:"web_url,omitempty"`
	// Artifacts is the job's artifact list once ArtifactsKnown.
	Artifacts      []NexusArtifact `json:"artifacts,omitempty"`
	ArtifactsKnown bool            `json:"artifacts_known"`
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
	// ListNexusJobsByWorkItem returns the item's jobs, oldest first.
	ListNexusJobsByWorkItem(ctx context.Context, workItemID string) ([]*NexusJob, error)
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
}

// NexusJobs is the part of the Nexus job API Flow uses.
type NexusJobs interface {
	// SubmitJob queues the job document spec. A job with the same ID
	// returns ErrAlreadyExists.
	SubmitJob(ctx context.Context, spec json.RawMessage) (*NexusJobStatus, error)
	// GetJob returns ErrNotFound when Nexus has no such job.
	GetJob(ctx context.Context, jobID string) (*NexusJobStatus, error)
	// OpenArtifact streams one artifact of a build job.
	OpenArtifact(ctx context.Context, jobID, name string) (io.ReadCloser, error)
	// ReplayWebhook asks Nexus to send again every kept event of the
	// subscription after the webhook-id after ("" for all of them), and
	// returns how many it queued.
	ReplayWebhook(ctx context.Context, subscriptionID, after string) (int, error)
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
