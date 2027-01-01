// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A gate step with an approval subject (domain.GateSubjectConfig) ties its
// approvals to one exact action. moveItem saves the action when an item enters
// the gate; approvals name its digest and count only for that visit. Flow
// itself knows no kind of action: a config spells the action out, or names
// params for a resolver registered with WithGateSubjectResolver.

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// WithGateSubjectResolver lets gates use subjects of kind with params, which r
// resolves. Returns s for chaining.
func (s *Service) WithGateSubjectResolver(kind string, r domain.GateSubjectResolver) *Service {
	if s.subjectResolvers == nil {
		s.subjectResolvers = map[string]domain.GateSubjectResolver{}
	}
	s.subjectResolvers[kind] = r
	return s
}

func subjectRefused(format string, args ...any) error {
	return fmt.Errorf("%w: %w", domain.ErrGateSubjectRefused, fmt.Errorf(format, args...))
}

func stepSubject(step *domain.Step) *domain.GateSubjectConfig {
	if step == nil || step.Type != domain.StepTypeGate || step.Approval == nil {
		return nil
	}
	return step.Approval.Subject
}

// resolveGateSubject works out what approvals of item at the step it enters
// are for, or nil if the step has no approval subject.
func (s *Service) resolveGateSubject(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem, toStepID string) (*domain.GateSubject, error) {
	step := findStep(tmpl, toStepID)
	cfg := stepSubject(step)
	if cfg == nil {
		return nil, nil
	}
	g, err := s.resolveSubjectConfig(ctx, cfg, item)
	if err != nil {
		return nil, fmt.Errorf("the item cannot enter %s: %w", firstNonEmpty(step.Name, step.Key), err)
	}
	g.ID, g.WorkItemID, g.StepID, g.Kind = newID("gsub"), item.ID, step.ID, cfg.Kind
	g.Digest = g.ComputeDigest()
	return g, nil
}

func (s *Service) resolveSubjectConfig(ctx context.Context, cfg *domain.GateSubjectConfig, item *domain.WorkItem) (*domain.GateSubject, error) {
	if cfg.Kind == domain.GateKindPeerRevision {
		return s.peerSubject(ctx, item)
	}
	if cfg.Kind == domain.GateKindWorkItemContent {
		return s.contentSubject(ctx, item)
	}
	resolver := s.subjectResolvers[cfg.Kind]
	if len(cfg.Params) == 0 {
		if resolver != nil {
			return nil, subjectRefused("a %s subject takes params, which Flow checks; ref and details would skip the checks", cfg.Kind)
		}
		return literalSubject(cfg, item)
	}
	if resolver == nil {
		return nil, subjectRefused("this Flow has nothing configured that can check a %s", cfg.Kind)
	}
	req := domain.GateSubjectRequest{Params: map[string]string{}, Build: func(ctx context.Context) (*domain.SinkBuild, error) {
		return s.latestSinkBuild(ctx, item)
	}}
	for k, v := range cfg.Params {
		// The resolver knows which params it needs.
		req.Params[k], _ = expandSubjectValue(v, item)
	}
	g, err := resolver.ResolveGateSubject(ctx, req)
	if err != nil {
		return nil, err
	}
	if !domain.ImmutableRef(g.Ref) {
		return nil, subjectRefused("%q is not a full commit SHA or SHA-256 digest", g.Ref)
	}
	return g, nil
}

// literalSubject is the subject of a config that spells the action out.
func literalSubject(cfg *domain.GateSubjectConfig, item *domain.WorkItem) (*domain.GateSubject, error) {
	expand := func(what, v string) (string, error) {
		out, missing := expandSubjectValue(v, item)
		if missing != "" {
			return "", subjectRefused("%s needs the item's field %q, which is empty or not a string", what, missing)
		}
		return out, nil
	}
	g := &domain.GateSubject{}
	var err error
	if g.Ref, err = expand("ref", cfg.Ref); err != nil {
		return nil, err
	}
	if !domain.ImmutableRef(g.Ref) {
		return nil, subjectRefused("ref %q is not a full commit SHA or SHA-256 digest", g.Ref)
	}
	for _, d := range cfg.Details {
		if d.Value, err = expand(d.Key, d.Value); err != nil {
			return nil, err
		}
		g.Details = append(g.Details, d)
	}
	return g, nil
}

// expandSubjectValue fills in the placeholders of v. missing names the first
// field the item has no text in; it is replaced by nothing.
func expandSubjectValue(v string, item *domain.WorkItem) (out, missing string) {
	out = nexusPlaceholder.ReplaceAllStringFunc(v, func(m string) string {
		name := strings.TrimSpace(strings.Trim(m, "{}"))
		switch name {
		case "item.id":
			return item.ID
		case "item.instance_id":
			return item.InstanceID
		}
		field := strings.TrimPrefix(name, "field.")
		val, _ := nexusFieldValue(item.Fields, field)
		if val = strings.TrimSpace(val); val == "" && missing == "" {
			missing = field
		}
		return val
	})
	return out, missing
}

// jobSink returns the output sink and the build ref of the job document Flow
// submitted; the sink is nil when it has none.
func jobSink(j *domain.NexusJob) (*nexusv1.JobOutputSink, string, error) {
	var doc struct {
		OutputSink json.RawMessage `json:"output_sink"`
		Build      struct {
			Ref string `json:"ref"`
		} `json:"build"`
	}
	if len(j.Spec) == 0 {
		return nil, "", nil
	}
	if err := json.Unmarshal(j.Spec, &doc); err != nil {
		return nil, "", err
	}
	if len(doc.OutputSink) == 0 || string(doc.OutputSink) == "null" {
		return nil, doc.Build.Ref, nil
	}
	sink := &nexusv1.JobOutputSink{}
	if err := wire.Unmarshal(doc.OutputSink, sink); err != nil {
		return nil, "", err
	}
	return sink, doc.Build.Ref, nil
}

// latestSinkBuild returns the newest job Flow submitted for item that has an
// output sink, if it ended well and its receipt fits what Flow submitted. An
// older job never stands in for a newer one that failed or still runs. Job ID,
// target and commit are those Flow submitted, so the build must have been
// submitted by commit; what Nexus and the receipt say can only refuse it.
func (s *Service) latestSinkBuild(ctx context.Context, item *domain.WorkItem) (*domain.SinkBuild, error) {
	jobs, err := s.store.ListNexusJobsByWorkItem(ctx, item.ID)
	if err != nil {
		return nil, err
	}
	var job *domain.NexusJob
	var sink *nexusv1.JobOutputSink
	var ref string
	for _, j := range jobs {
		if job != nil && j.Seq < job.Seq {
			continue
		}
		sk, r, err := jobSink(j)
		if err != nil {
			return nil, subjectRefused("the output sink of job %s cannot be read: %w", j.JobID, err)
		}
		if sk != nil {
			job, sink, ref = j, sk, r
		}
	}
	if job == nil {
		return nil, subjectRefused("Flow submitted no build with an output sink for this item, so there is no receipt")
	}
	if !fullSHA.MatchString(ref) {
		return nil, subjectRefused("job %s was submitted with build.ref %q, which is not a full lowercase commit SHA; submit the build by commit", job.JobID, ref)
	}
	// The events may have come in another order, or not at all.
	if (job.SinkReceipt == nil || job.Commit == "") && !nexusJobUnsubmitted(job.State) && s.nexus != nil {
		st, err := s.nexus.getJob(ctx, job)
		if err != nil {
			return nil, fmt.Errorf("read job %s from Nexus: %w", job.JobID, err)
		}
		release, err := s.admitJob(job)
		if err != nil {
			return nil, fmt.Errorf("read job %s from Nexus: %w", job.JobID, err)
		}
		defer release()
		if job, err = s.updateNexusJob(ctx, job.JobID, func(j *domain.NexusJob) { applyNexusStatus(j, st) }); err != nil {
			return nil, err
		}
	}
	r := job.SinkReceipt
	switch {
	case job.State != domain.NexusJobDone:
		return nil, subjectRefused("the item's latest build, job %s, is %s, not done", job.JobID, job.State)
	case r == nil:
		return nil, subjectRefused("job %s has no receipt from its output sink", job.JobID)
	case r.Type != sink.GetType():
		return nil, subjectRefused("the receipt of job %s is from a %q sink, but Flow asked for %q", job.JobID, r.Type, sink.GetType())
	case !sha256Hex.MatchString(r.Digest):
		return nil, subjectRefused("the receipt of job %s has no valid digest", job.JobID)
	case job.Commit == "":
		return nil, subjectRefused("Nexus did not report the commit job %s built", job.JobID)
	case job.Commit != ref:
		return nil, subjectRefused("job %s built commit %s, but Flow asked for %s", job.JobID, job.Commit, ref)
	}
	return &domain.SinkBuild{JobID: job.JobID, SinkType: sink.GetType(), Target: sink.GetTarget(), Commit: ref, Receipt: *r}, nil
}

// currentSubject returns what approvals of w at step are for, or nil if the
// step has no approval subject. An item that came to the gate without one
// (say, before the step had it) is refused.
func (s *Service) currentSubject(ctx context.Context, step *domain.Step, w *domain.WorkItem) (*domain.GateSubject, error) {
	if stepSubject(step) == nil {
		return nil, nil
	}
	g, err := s.store.LatestGateSubject(ctx, w.ID, step.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, subjectRefused("nothing was saved for this item when it entered the gate; reject it and enter the gate again")
	}
	if err != nil {
		return nil, err
	}
	if g.Digest != g.ComputeDigest() {
		return nil, subjectRefused("the saved subject does not match its digest; reject the item and enter the gate again")
	}
	return g, nil
}

// ShownSubject returns what approvals of w at step are for, as GateDecisions
// does, or nil if there is nothing to approve: no approval subject, or none
// that could be approved.
func (s *Service) ShownSubject(ctx context.Context, step *domain.Step, w *domain.WorkItem) (*domain.GateSubject, error) {
	g, err := s.currentSubject(ctx, step, w)
	if errors.Is(err, domain.ErrGateSubjectRefused) {
		return nil, nil
	}
	return g, err
}

// HasSubject reports whether step is a gate whose approvals are for a subject.
func HasSubject(step *domain.Step) bool { return stepSubject(step) != nil }

// checkSubjectDigest refuses an approval that does not name the digest of cur,
// the gate's saved subject.
func checkSubjectDigest(cur *domain.GateSubject, digest string) error {
	digest = strings.TrimSpace(digest)
	switch {
	case cur == nil && digest != "":
		return fmt.Errorf("%w: this gate has no approval subject", domain.ErrGateSubjectMismatch)
	case cur == nil || digest == cur.Digest:
		return nil
	case digest == "":
		return fmt.Errorf("%w: this gate approves one exact %s. Read it at GET /v1/items/%s/gate and send its digest as subject_digest", domain.ErrGateSubjectMismatch, cur.Kind, cur.WorkItemID)
	}
	return fmt.Errorf("%w: the gate now holds another %s than the one you approved. Read GET /v1/items/%s/gate again", domain.ErrGateSubjectMismatch, cur.Kind, cur.WorkItemID)
}

// requiresSignature reports whether step is a gate that refuses decisions
// without a signature.
func requiresSignature(step *domain.Step) bool {
	return step != nil && step.Type == domain.StepTypeGate && step.Approval != nil && step.Approval.RequireSignature
}

// checkSignature refuses a decision at step without a signature if the gate
// requires one, and one that is incomplete. It never says that sig is valid.
func checkSignature(step *domain.Step, sig *domain.ApprovalSignature) error {
	if sig == nil && requiresSignature(step) {
		return fmt.Errorf("%w: the gate %s takes only signed approvals and rejections, and Flow got none with this one", domain.ErrSignatureRequired, firstNonEmpty(step.Name, step.Key))
	}
	return sig.Validate()
}

// subjectApprovals keeps the approvals and rejections given for the current
// visit's subject. At a gate without one it drops those given for a subject.
// At a gate that requires signatures it drops those without one, given before
// the gate required it.
func (s *Service) subjectApprovals(ctx context.Context, step *domain.Step, w *domain.WorkItem, list []*domain.Approval) ([]*domain.Approval, error) {
	want := ""
	if stepSubject(step) != nil {
		g, err := s.store.LatestGateSubject(ctx, w.ID, step.ID)
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		want = g.ID
	}
	kept := list[:0:0]
	for _, a := range list {
		if a.SubjectID == want && (a.Signature != nil || !requiresSignature(step)) {
			kept = append(kept, a)
		}
	}
	return kept, nil
}

// Kinds of approver (domain.Approval.ApproverKind).
const (
	ApproverUser     = "user"
	ApproverAgent    = "agent"
	ApproverService  = "service"
	ApproverExternal = "external"
)

// Approver is the authenticated principal behind a decision.
type Approver struct {
	Kind      string
	Principal string
	// Verified reports that the caller's own sign-in or credential, or for an
	// answer in chat Hive's directory, proves who they are. A key under another
	// one's name does not.
	Verified bool
}

// ApproverOf names the principal of a caller by its sign-in. A caller that is
// not a person is an agent if Hive's directory has it, else a service; without
// a directory its kind stays empty.
func (s *Service) ApproverOf(ctx context.Context, subject, name string, person, external bool) Approver {
	switch {
	case subject == "":
		return Approver{}
	case external:
		return Approver{Kind: ApproverExternal, Principal: subject}
	case person:
		return Approver{Kind: ApproverUser, Principal: subject}
	}
	list := s.listPrincipals(ctx)
	for _, p := range list {
		if p.Kind == "agent" && (p.Principal == subject || strings.EqualFold(p.Username, name)) {
			return Approver{Kind: ApproverAgent, Principal: p.Principal}
		}
	}
	if len(list) == 0 {
		return Approver{Principal: subject}
	}
	return Approver{Kind: ApproverService, Principal: subject}
}
