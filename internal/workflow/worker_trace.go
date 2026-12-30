// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	adjutantv1 "github.com/Work-Fort/Proto/gen/go/workfort/adjutant/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/tracescrub"
)

// Worker trace capture (see domain.WorkerTracePolicy). It is off unless the
// database holds an enabled policy for the instance, the item and the repo, and
// the spawn's image is on the policy's allowlist. Nothing here may fail or
// delay a worker's start, teardown or hand-in.

// EnvWorkerTrace is the worker env variable that holds the protojson of an
// adjutant.v1.WorkerTraceConfig. Flow sets it only for a traced attempt and
// removes any value that config put there.
const EnvWorkerTrace = "ADJUTANT_WORKER_TRACE_JSON"

// Limits of listing a trace.
const (
	defaultTracePageSize = 100
	maxTracePageSize     = 500
	// traceBodyLimit is how much of a request body Flow reads: the request
	// limit plus room for JSON whitespace and field names.
	traceBodyLimit = 2 * domain.TraceMaxRequestBytes
	// tracePruneInterval is how often expired traces are looked for.
	tracePruneInterval = time.Hour
)

// Errors of the trace endpoints.
var (
	// ErrTraceForbidden is the only answer to a caller that may not append: it
	// says nothing about why.
	ErrTraceForbidden = fmt.Errorf("%w: worker trace", domain.ErrPermissionDenied)
	// ErrTraceBadRequest wraps a malformed append. Its text never holds event
	// content.
	ErrTraceBadRequest = fmt.Errorf("%w: invalid worker trace", domain.ErrValidation)
)

// TraceAppendError is a rejected append (409): a conflict or a gap.
type TraceAppendError struct {
	Code        flowv1.WorkerTraceErrorCode
	AcceptedSeq int64
}

func (e *TraceAppendError) Error() string {
	if e.Code == flowv1.WorkerTraceErrorCode_WORKER_TRACE_ERROR_CODE_GAP {
		return domain.ErrTraceGap.Error()
	}
	return domain.ErrTraceConflict.Error()
}

// TraceTooLargeError is an append over a limit (413). The attempt is marked
// incomplete.
type TraceTooLargeError struct{ AcceptedSeq int64 }

func (e *TraceTooLargeError) Error() string { return "worker trace append is over a limit" }

// TraceCapabilityHash is what Flow stores of an append capability.
func TraceCapabilityHash(capability string) string {
	sum := sha256.Sum256([]byte(capability))
	return hex.EncodeToString(sum[:])
}

// Where a traced worker finds its append capability: Nexus puts it at
// /run/nexus/secrets/<name>. Only Adjutant's runner user may read it; the
// worker's tools run as another user.
const (
	traceCapabilityFile = "flow-trace-capability"
	traceCapabilityMode = 0o400
	traceRunnerID       = 999 // uid and gid
)

// newTraceCapability returns a new append capability: 32 random bytes, encoded
// so that they fit in a header.
func newTraceCapability() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

// traceLaunch is the trace capture of one worker start. The attempt is stored
// only when a worker with the capability is about to start (see open), so a
// start that finds a worker running already leaves that worker's attempt alone.
type traceLaunch struct {
	attempt              *domain.WorkerTraceAttempt
	policy               *domain.WorkerTracePolicy
	kernel, launchPolicy string
	capability           domain.SecretFile
	opened               bool
	open                 func(context.Context, *domain.WorkerTraceAttempt)
}

// apply returns spec with the trace config and the append capability when its
// combination is allowlisted, and without them otherwise. The env is copied,
// never changed in place.
func (t *traceLaunch) apply(spec domain.WorkerSpec) domain.WorkerSpec {
	env := maps.Clone(spec.Env)
	delete(env, EnvWorkerTrace)
	spec.Env, spec.TraceAttemptID, spec.SecretFiles = env, "", nil
	if t == nil || !t.policy.Allows(spec.Image, t.kernel, t.launchPolicy) {
		return spec
	}
	cfg, err := wire.Marshal(&adjutantv1.WorkerTraceConfig{Enabled: true, AttemptId: t.attempt.AttemptID, MaxBytes: t.attempt.MaxBytes})
	if err != nil {
		return spec
	}
	if env == nil {
		env = map[string]string{}
		spec.Env = env
	}
	env[EnvWorkerTrace] = string(cfg)
	spec.TraceAttemptID = t.attempt.AttemptID
	spec.SecretFiles = []domain.SecretFile{t.capability}
	next := spec.BeforeStart
	spec.BeforeStart = func(ctx context.Context, at domain.WorkerPlacement) {
		if !t.opened { // a start that moves to another node calls this again
			t.opened = true
			t.open(ctx, t.attempt)
		}
		if next != nil {
			next(ctx, at)
		}
	}
	return spec
}

// beginTrace prepares the trace attempt of a start, with a new capability, if
// the policy covers the item. It returns nil otherwise.
func (s *Service) beginTrace(ctx context.Context, spec domain.WorkerSpec) *traceLaunch {
	if l, ok := s.workers.launcher.(domain.SecretFileLauncher); !ok || !l.DeliversSecretFiles() {
		return nil // the capability could not reach the worker
	}
	pol, err := s.store.GetWorkerTracePolicy(ctx, spec.InstanceID)
	if err != nil {
		if !errors.Is(err, domain.ErrNotFound) {
			log.Warn("worker trace policy not read; no trace is captured", "work_item", spec.WorkItemID, "err", err)
		}
		return nil
	}
	if !pol.Enabled || pol.WorkItemID != spec.WorkItemID || len(pol.Images) == 0 {
		return nil
	}
	item, inst, _, cfg, ok, err := s.itemWorkerContext(ctx, spec.WorkItemID)
	if err != nil || !ok || pol.Repo == "" || pol.Repo != workerRepo(cfg, inst, item) {
		return nil
	}
	maxBytes := pol.MaxBytes
	if maxBytes <= 0 || maxBytes > domain.TraceMaxAttemptBytes {
		maxBytes = domain.TraceMaxAttemptBytes
	}
	days := func(v, def int) int {
		if v <= 0 {
			return def
		}
		return v
	}
	capability := newTraceCapability()
	return &traceLaunch{
		policy: pol, kernel: cfg.Kernel, launchPolicy: cfg.LaunchPolicy, open: s.openTrace,
		capability: domain.SecretFile{Name: traceCapabilityFile, Content: []byte(capability), Mode: traceCapabilityMode, UID: traceRunnerID, GID: traceRunnerID},
		attempt: &domain.WorkerTraceAttempt{
			AttemptID: rand.Text(), WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID,
			CapabilityHash: TraceCapabilityHash(capability),
			Isolation:      domain.TraceIsolationVerified, MaxBytes: maxBytes,
			RetentionDays:           days(pol.RetentionDays, domain.DefaultTraceRetentionDays),
			IncompleteRetentionDays: days(pol.IncompleteRetentionDays, domain.DefaultTraceIncompleteRetentionDays),
		},
	}
}

// openTrace stores a new attempt, which closes the item's earlier one and so
// revokes its capability. If it can't be stored, the worker's appends are refused.
func (s *Service) openTrace(ctx context.Context, att *domain.WorkerTraceAttempt) {
	if err := s.store.CreateWorkerTraceAttempt(ctx, att); err != nil {
		log.Warn("worker trace attempt not stored; no trace is captured", "work_item", att.WorkItemID, "err", err)
		s.closeTraces(ctx, att.WorkItemID)
	}
}

// settleTrace ends the attempt of a start that did not give a traced worker. It
// returns the spec that was used as the rest of Flow may see it: without the
// capability, and without an attempt that no worker got.
func (s *Service) settleTrace(ctx context.Context, t *traceLaunch, used domain.WorkerSpec, err error) domain.WorkerSpec {
	used.SecretFiles = nil
	if t == nil || !t.opened {
		used.TraceAttemptID = ""
		return used
	}
	if err != nil || used.TraceAttemptID != t.attempt.AttemptID {
		s.closeTraces(ctx, t.attempt.WorkItemID)
	}
	return used
}

// closeTraces closes the open trace attempts of an item: nothing more can be
// appended, and the retention clock starts.
func (s *Service) closeTraces(ctx context.Context, itemID string) {
	if _, err := s.store.CloseWorkerTraceAttempts(context.WithoutCancel(ctx), itemID, time.Now().UTC()); err != nil {
		log.Warn("worker trace attempts not closed", "work_item", itemID, "err", err)
	}
}

// pruneTraces deletes the traces whose retention ended. Only the reconciler
// calls it.
func (s *Service) pruneTraces(ctx context.Context) {
	w := s.workers
	now := w.now()
	if !w.tracesPruned.IsZero() && now.Sub(w.tracesPruned) < tracePruneInterval {
		return
	}
	w.tracesPruned = now
	n, err := s.store.PruneWorkerTraces(ctx, now.UTC())
	if err != nil {
		log.Warn("expired worker traces not deleted", "err", err)
	} else if n > 0 {
		log.Info("deleted expired worker traces", "count", n)
	}
}

// AuthorizeTraceAppend returns the item's open attempt when the caller is the
// instance's worker and holds that attempt's capability. Anything else is
// ErrTraceForbidden, whatever the reason, and nothing is read from the request
// or changed before it passes.
func (s *Service) AuthorizeTraceAppend(ctx context.Context, itemID, capability string, callerIDs []string) (*domain.WorkerTraceAttempt, error) {
	item, err := s.store.GetWorkItem(ctx, itemID)
	if err != nil {
		return nil, ErrTraceForbidden
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return nil, ErrTraceForbidden
	}
	cfg, ok := runtimeConfig(inst)
	if !ok || !slices.ContainsFunc(callerIDs, func(id string) bool {
		id = strings.TrimSpace(id)
		return id != "" && slices.ContainsFunc(cfg.WorkerIdentity, func(w string) bool { return strings.EqualFold(w, id) })
	}) {
		return nil, ErrTraceForbidden
	}
	att, err := s.store.LiveWorkerTraceAttempt(ctx, itemID)
	if err != nil {
		return nil, ErrTraceForbidden
	}
	pol, err := s.store.GetWorkerTracePolicy(ctx, inst.ID)
	if err != nil || !pol.Enabled || pol.WorkItemID != itemID {
		return nil, ErrTraceForbidden
	}
	got := []byte(TraceCapabilityHash(capability))
	if capability == "" || att.CapabilityHash == "" || subtle.ConstantTimeCompare(got, []byte(att.CapabilityHash)) != 1 {
		return nil, ErrTraceForbidden
	}
	return att, nil
}

// AppendWorkerTraceTooLarge marks the attempt incomplete for a request body
// over the limit, and returns the error to answer with.
func (s *Service) AppendWorkerTraceTooLarge(ctx context.Context, att *domain.WorkerTraceAttempt) error {
	return s.traceTooLarge(ctx, att.AttemptID, att.AcceptedSeq)
}

func (s *Service) traceTooLarge(ctx context.Context, attemptID string, accepted int64) error {
	if err := s.store.MarkWorkerTraceIncomplete(ctx, attemptID); err != nil {
		log.Warn("worker trace not marked incomplete", "err", err)
	}
	if cur, err := s.store.GetWorkerTraceAttempt(ctx, attemptID); err == nil {
		accepted = cur.AcceptedSeq
	}
	return &TraceTooLargeError{AcceptedSeq: accepted}
}

func traceJSON(ev *adjutantv1.WorkerTraceEvent) (string, error) {
	b, err := wire.Marshal(ev)
	return string(b), err
}

// AppendWorkerTrace validates, scrubs and stores events for an attempt that
// AuthorizeTraceAppend returned. Event content never reaches an error.
func (s *Service) AppendWorkerTrace(ctx context.Context, att *domain.WorkerTraceAttempt, req *flowv1.AppendWorkerTraceRequest) (*flowv1.AppendWorkerTraceResponse, error) {
	if req.GetAttemptId() != att.AttemptID {
		return nil, ErrTraceForbidden
	}
	events := req.GetEvents()
	if len(events) > domain.TraceMaxEventsPerRequest {
		return nil, s.traceTooLarge(ctx, att.AttemptID, att.AcceptedSeq)
	}
	stored := make([]domain.StoredTraceEvent, 0, len(events))
	total := 0
	for i, ev := range events {
		raw, err := traceJSON(ev)
		if err != nil {
			return nil, fmt.Errorf("%w: event %d cannot be encoded", ErrTraceBadRequest, i)
		}
		if len(raw) > domain.TraceMaxEventBytes {
			return nil, s.traceTooLarge(ctx, att.AttemptID, att.AcceptedSeq)
		}
		if total += len(raw); total > domain.TraceMaxRequestBytes {
			return nil, s.traceTooLarge(ctx, att.AttemptID, att.AcceptedSeq)
		}
		if err := validateTraceEvent(att.AttemptID, events, i); err != nil {
			return nil, err
		}
		clean, counts := tracescrub.Event(ev)
		cleanJSON, err := traceJSON(clean)
		if err != nil {
			return nil, fmt.Errorf("%w: event %d cannot be encoded", ErrTraceBadRequest, i)
		}
		se := domain.StoredTraceEvent{Seq: ev.GetSeq(), JSON: cleanJSON, Redactions: counts}
		switch b := clean.GetBody().(type) {
		case *adjutantv1.WorkerTraceEvent_Start:
			se.Kind = "start"
		case *adjutantv1.WorkerTraceEvent_AssistantText:
			se.Kind = "assistant_text"
		case *adjutantv1.WorkerTraceEvent_ToolCall:
			se.Kind, se.CallID = "tool_call", b.ToolCall.GetCallId()
		case *adjutantv1.WorkerTraceEvent_ToolResult:
			se.Kind, se.CallID = "tool_result", b.ToolResult.GetCallId()
		case *adjutantv1.WorkerTraceEvent_FinalAnswer:
			se.Kind = "final_answer"
		case *adjutantv1.WorkerTraceEvent_End:
			se.Kind, se.End = "end", true
			se.EndComplete = b.End.GetStatus() == adjutantv1.WorkerTraceEndStatus_WORKER_TRACE_END_STATUS_COMPLETE
		}
		stored = append(stored, se)
	}
	accepted, err := s.store.AppendWorkerTraceEvents(ctx, domain.TraceAppend{AttemptID: att.AttemptID, Events: stored})
	switch {
	case err == nil:
		return &flowv1.AppendWorkerTraceResponse{AcceptedThroughSeq: accepted}, nil
	case errors.Is(err, domain.ErrTraceConflict):
		return nil, &TraceAppendError{Code: flowv1.WorkerTraceErrorCode_WORKER_TRACE_ERROR_CODE_CONFLICT, AcceptedSeq: accepted}
	case errors.Is(err, domain.ErrTraceGap):
		return nil, &TraceAppendError{Code: flowv1.WorkerTraceErrorCode_WORKER_TRACE_ERROR_CODE_GAP, AcceptedSeq: accepted}
	case errors.Is(err, domain.ErrTraceInvalid):
		return nil, fmt.Errorf("%w: an event does not fit the ones stored before it", ErrTraceBadRequest)
	case errors.Is(err, domain.ErrTraceLimit):
		return nil, s.traceTooLarge(ctx, att.AttemptID, accepted)
	case errors.Is(err, domain.ErrTraceClosed):
		return nil, ErrTraceForbidden
	}
	log.Warn("worker trace not stored", "work_item", att.WorkItemID, "err", err)
	return nil, fmt.Errorf("worker trace not stored")
}

// validateTraceEvent checks events[i] on its own and against the request: the
// version, the attempt, the body, the order, and that start comes first and
// end last.
func validateTraceEvent(attemptID string, events []*adjutantv1.WorkerTraceEvent, i int) error {
	ev := events[i]
	bad := func(why string) error { return fmt.Errorf("%w: event %d: %s", ErrTraceBadRequest, i, why) }
	if ev.GetVersion() != 1 {
		return bad("unsupported version")
	}
	if ev.GetAttemptId() != attemptID {
		return bad("wrong attempt_id")
	}
	if ev.GetSeq() < 1 {
		return bad("seq must be at least 1")
	}
	if i > 0 && ev.GetSeq() != events[i-1].GetSeq()+1 {
		return bad("seq is not contiguous")
	}
	_, isStart := ev.GetBody().(*adjutantv1.WorkerTraceEvent_Start)
	_, isEnd := ev.GetBody().(*adjutantv1.WorkerTraceEvent_End)
	switch {
	case ev.GetBody() == nil:
		return bad("no body")
	case isStart != (ev.GetSeq() == 1):
		return bad("only the first event is a start event, and it is one")
	case isEnd && i != len(events)-1:
		return bad("an end event must be last")
	}
	return nil
}

// ListWorkerTrace returns a page of a trace and audits the read. attemptID may
// be empty for the item's newest attempt.
func (s *Service) ListWorkerTrace(ctx context.Context, itemID, reader string, req *flowv1.ListWorkerTraceRequest) (*flowv1.ListWorkerTraceResponse, error) {
	item, err := s.store.GetWorkItem(ctx, itemID)
	if err != nil {
		return nil, err
	}
	var att *domain.WorkerTraceAttempt
	if req.GetAttemptId() == "" {
		att, err = s.store.LatestWorkerTraceAttempt(ctx, itemID)
	} else if att, err = s.store.GetWorkerTraceAttempt(ctx, req.GetAttemptId()); err == nil && att.WorkItemID != itemID {
		err = domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%w: worker trace", domain.ErrNotFound)
	}
	var after int64
	if tok := req.GetPageToken(); tok != "" {
		if after, err = strconv.ParseInt(tok, 10, 64); err != nil || after < 0 {
			return nil, fmt.Errorf("%w: page_token is not one this API returned", domain.ErrValidation)
		}
	}
	size := int(req.GetPageSize())
	if size <= 0 {
		size = defaultTracePageSize
	}
	size = min(size, maxTracePageSize)
	rows, err := s.store.ListWorkerTraceEvents(ctx, att.AttemptID, after, size+1)
	if err != nil {
		return nil, err
	}
	resp := &flowv1.ListWorkerTraceResponse{}
	if len(rows) > size {
		rows = rows[:size]
		resp.NextPageToken = strconv.FormatInt(rows[len(rows)-1].Seq, 10)
	}
	for _, r := range rows {
		ev := &adjutantv1.WorkerTraceEvent{}
		if err := wire.Unmarshal([]byte(r.JSON), ev); err != nil {
			return nil, fmt.Errorf("stored worker trace event %d cannot be read", r.Seq)
		}
		resp.Events = append(resp.Events, ev)
	}
	resp.Complete = resp.NextPageToken == "" && att.Complete()
	inst, _ := s.store.GetInstance(ctx, item.InstanceID)
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventWorkerTraceRead, AgentID: reader, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{
			"work_item_id": itemID, "attempt_id": att.AttemptID, "reader": reader,
			"after_seq": after, "events": len(resp.Events),
		}),
	})
	return resp, nil
}
