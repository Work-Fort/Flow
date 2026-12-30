// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Worker trace limits (all counted on encoded protojson bytes).
const (
	TraceMaxEventsPerRequest = 256
	TraceMaxRequestBytes     = 1 << 20
	TraceMaxEventBytes       = 64 << 10
	TraceMaxAttemptBytes     = 32 << 20

	// DefaultTraceRetentionDays and DefaultTraceIncompleteRetentionDays are the
	// days after an attempt closes that its trace is kept.
	DefaultTraceRetentionDays           = 30
	DefaultTraceIncompleteRetentionDays = 7
)

// Errors of appending a worker trace.
var (
	// ErrTraceConflict: an event differs from the stored one with the same seq.
	ErrTraceConflict = errors.New("trace event conflicts with the stored event")
	// ErrTraceGap: the first event does not continue the stored sequence.
	ErrTraceGap = errors.New("trace events do not continue the stored sequence")
	// ErrTraceClosed: the attempt is closed or superseded.
	ErrTraceClosed = errors.New("trace attempt is closed")
	// ErrTraceInvalid: an event does not fit the events stored before it (a
	// tool result without its call, a repeated call ID).
	ErrTraceInvalid = errors.New("trace event does not fit the stored events")
	// ErrTraceLimit: an append would exceed the attempt's byte budget.
	ErrTraceLimit = errors.New("trace attempt is over its byte budget")
)

// TraceIsolationStatus says whether the worker's isolation was verified. Only
// Flow sets it, from the policy's image allowlist.
type TraceIsolationStatus string

const (
	TraceIsolationUnverified TraceIsolationStatus = "unverified"
	TraceIsolationVerified   TraceIsolationStatus = "verified"
)

// TraceImage is an allowlisted combination that passed the isolation canary: a
// digest-pinned worker image, the kernel and the launch policy.
type TraceImage struct {
	Image        string `json:"image"`
	Kernel       string `json:"kernel,omitempty"`
	LaunchPolicy string `json:"launch_policy,omitempty"`
}

// Valid reports whether the image reference is pinned to a digest, and the
// kernel and the launch policy are named. An entry without all three allows
// nothing: a canary run only covers the combination it ran in.
func (i TraceImage) Valid() bool {
	_, digest, ok := strings.Cut(i.Image, "@sha256:")
	return ok && len(digest) == 64 && i.Kernel != "" && i.LaunchPolicy != ""
}

// WorkerTracePolicy turns worker trace capture on for one approved instance,
// repo and pilot item. There is no policy, or a disabled one, by default.
type WorkerTracePolicy struct {
	InstanceID string
	Enabled    bool
	Repo       string
	WorkItemID string
	Images     []TraceImage
	// MaxBytes is the byte budget of an attempt (0: TraceMaxAttemptBytes).
	MaxBytes int64
	// RetentionDays and IncompleteRetentionDays are how long after an attempt
	// closes its trace is kept (0: the defaults).
	RetentionDays           int
	IncompleteRetentionDays int
	UpdatedAt               time.Time
}

// Allows reports whether a worker with this image, kernel and launch policy
// passed the canary.
func (p *WorkerTracePolicy) Allows(image, kernel, launchPolicy string) bool {
	for _, i := range p.Images {
		if i.Valid() && i == (TraceImage{Image: image, Kernel: kernel, LaunchPolicy: launchPolicy}) {
			return true
		}
	}
	return false
}

// WorkerTraceAttempt is the trace of one worker spawn.
type WorkerTraceAttempt struct {
	AttemptID  string
	WorkItemID string
	InstanceID string
	// CapabilityHash is the sha256 (hex) of the append capability that the
	// attempt's worker got. The capability itself is never stored.
	CapabilityHash string
	Isolation      TraceIsolationStatus
	MaxBytes       int64
	// Redactions counts the spans the scrubber replaced, by kind.
	Redactions    map[string]int
	AcceptedSeq   int64
	Bytes         int64
	EndEvent      bool // an end event is stored
	EndComplete   bool // ... and it says the capture was complete
	MarkedPartial bool // a limit was hit
	// Incomplete is set when the attempt closes without a complete trace.
	Incomplete              bool
	RetentionDays           int
	IncompleteRetentionDays int
	CreatedAt               time.Time
	ClosedAt                *time.Time
}

// Complete reports whether the stored trace is the whole attempt.
func (a *WorkerTraceAttempt) Complete() bool {
	return a.EndEvent && a.EndComplete && !a.MarkedPartial && !a.Incomplete
}

// Expiry is when the attempt's trace is deleted; zero while it is open.
func (a *WorkerTraceAttempt) Expiry() time.Time {
	if a.ClosedAt == nil {
		return time.Time{}
	}
	days := a.RetentionDays
	if !a.Complete() {
		days = a.IncompleteRetentionDays
	}
	return a.ClosedAt.Add(time.Duration(days) * 24 * time.Hour)
}

// StoredTraceEvent is one sanitized event: its protojson.
type StoredTraceEvent struct {
	Seq  int64
	JSON string
	// Kind is the event body: start, assistant_text, tool_call, tool_result,
	// final_answer or end. CallID is that of a tool call or result.
	Kind, CallID string
	// Redactions counts the spans the scrubber replaced in this event, by kind.
	Redactions map[string]int
	// End marks an end event; EndComplete says it reports a complete capture.
	End, EndComplete bool
}

// TraceAppend is an append to an attempt.
type TraceAppend struct {
	AttemptID string
	Events    []StoredTraceEvent
}

// WorkerTraceStore persists worker trace policies, attempts and events.
type WorkerTraceStore interface {
	// GetWorkerTracePolicy returns ErrNotFound without a policy.
	GetWorkerTracePolicy(ctx context.Context, instanceID string) (*WorkerTracePolicy, error)
	PutWorkerTracePolicy(ctx context.Context, p *WorkerTracePolicy) error
	// CreateWorkerTraceAttempt stores a new attempt and closes the item's open
	// ones as superseded, in one step.
	CreateWorkerTraceAttempt(ctx context.Context, a *WorkerTraceAttempt) error
	// GetWorkerTraceAttempt returns ErrNotFound for an unknown attempt.
	GetWorkerTraceAttempt(ctx context.Context, attemptID string) (*WorkerTraceAttempt, error)
	// LiveWorkerTraceAttempt returns the item's open attempt, or ErrNotFound.
	LiveWorkerTraceAttempt(ctx context.Context, workItemID string) (*WorkerTraceAttempt, error)
	// LatestWorkerTraceAttempt returns the item's newest attempt, or ErrNotFound.
	LatestWorkerTraceAttempt(ctx context.Context, workItemID string) (*WorkerTraceAttempt, error)
	// SetWorkerTraceCapability stores the hash of an open attempt's capability.
	SetWorkerTraceCapability(ctx context.Context, attemptID, hash string) error
	// AppendWorkerTraceEvents stores events of an open attempt, atomically.
	// Events at or below the stored sequence must equal the stored ones;
	// the rest must continue it. It returns the stored sequence and
	// ErrTraceConflict, ErrTraceGap, ErrTraceClosed or ErrTraceLimit.
	AppendWorkerTraceEvents(ctx context.Context, a TraceAppend) (int64, error)
	// MarkWorkerTraceIncomplete marks an open attempt as cut short.
	MarkWorkerTraceIncomplete(ctx context.Context, attemptID string) error
	// CloseWorkerTraceAttempts closes the item's open attempts; one without a
	// complete trace is marked incomplete. It returns how many it closed.
	CloseWorkerTraceAttempts(ctx context.Context, workItemID string, at time.Time) (int, error)
	// ListWorkerTraceEvents returns up to limit events after afterSeq.
	ListWorkerTraceEvents(ctx context.Context, attemptID string, afterSeq int64, limit int) ([]StoredTraceEvent, error)
	// PruneWorkerTraces deletes the attempts, with their events, whose
	// retention ended before now. It returns how many.
	PruneWorkerTraces(ctx context.Context, now time.Time) (int, error)
}
