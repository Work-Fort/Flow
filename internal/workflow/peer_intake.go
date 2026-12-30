// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PeerIntakeAdapterType is the integration config that opts an instance into
// intakes of other forts.
const PeerIntakeAdapterType = "peer_intake"

// PeerMapping is one entry in an instance's list of peers.
type PeerMapping struct {
	// Principal is the authenticated subject that submits.
	Principal string `json:"principal"`
	// SourceFortID is the fort that Principal stands for.
	SourceFortID string `json:"source_fort_id"`
	// CombineFetchPeerPrincipal is this fort's own identity at the Combine of the
	// peer: whom the peer makes its offers to.
	CombineFetchPeerPrincipal string `json:"combine_fetch_peer_principal"`
}

type peerIntakeConfig struct {
	Peers []PeerMapping `json:"peers"`
}

func parsePeerIntakeConfig(raw json.RawMessage) ([]PeerMapping, error) {
	var cfg peerIntakeConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %s config: %w", domain.ErrValidation, PeerIntakeAdapterType, err)
	}
	seen := map[string]bool{}
	for i, p := range cfg.Peers {
		for name, v := range map[string]string{"principal": p.Principal, "source_fort_id": p.SourceFortID, "combine_fetch_peer_principal": p.CombineFetchPeerPrincipal} {
			if v == "" || v != strings.TrimSpace(v) || strings.ContainsAny(v, "*\r\n\t") {
				return nil, fmt.Errorf("%w: %s config: peers[%d].%s must be one exact name", domain.ErrValidation, PeerIntakeAdapterType, i, name)
			}
		}
		if seen[p.Principal] {
			return nil, fmt.Errorf("%w: %s config: peers[%d].principal is listed twice", domain.ErrValidation, PeerIntakeAdapterType, i)
		}
		seen[p.Principal] = true
	}
	return cfg.Peers, nil
}

// peersOf returns an instance's list of peers, which is empty without a config.
func peersOf(configs []domain.IntegrationConfig) ([]PeerMapping, error) {
	var peers []PeerMapping
	found := false
	for _, c := range configs {
		if !strings.EqualFold(c.AdapterType, PeerIntakeAdapterType) {
			continue
		}
		if found {
			return nil, fmt.Errorf("%w: an instance has at most one %s config", domain.ErrValidation, PeerIntakeAdapterType)
		}
		found = true
		var err error
		if peers, err = parsePeerIntakeConfig(c.Config); err != nil {
			return nil, err
		}
	}
	return peers, nil
}

// CheckInstancePeerIntake refuses a list of peers that isn't exact.
func (s *Service) CheckInstancePeerIntake(configs []domain.IntegrationConfig) error {
	_, err := peersOf(configs)
	return err
}

// WithPeerIntake sets the ID of this fort, without which no intake is taken, and
// where imported revisions are read, nil without Combine. Returns s for chaining.
func (s *Service) WithPeerIntake(fortID string, revisions domain.PeerRevisions) *Service {
	s.fortID, s.peerRevisions = fortID, revisions
	return s
}

// PeerOf returns the entry of principal in the instance's list of peers now. It
// returns ErrPermissionDenied if there is none, also for an instance that doesn't
// exist.
func (s *Service) PeerOf(ctx context.Context, instanceID, principal string) (*PeerMapping, error) {
	denied := fmt.Errorf("%w: not a peer of this instance", domain.ErrPermissionDenied)
	inst, err := s.store.GetInstance(ctx, instanceID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, denied
	}
	if err != nil {
		return nil, err
	}
	p, err := findPeer(inst, principal)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, denied
	}
	if s.fortID == "" {
		log.Warn("a peer was refused: this Flow has no --fort-id", "instance", inst.ID)
		return nil, denied
	}
	return p, nil
}

func findPeer(inst *domain.WorkflowInstance, principal string) (*PeerMapping, error) {
	peers, err := peersOf(inst.IntegrationConfigs)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(peers, func(p PeerMapping) bool { return principal != "" && p.Principal == principal }); i >= 0 {
		return &peers[i], nil
	}
	return nil, nil
}

// IsPeer reports whether any instance lists one of names as a peer. A list that
// can't be read is an error, so that nobody passes because of it.
func (s *Service) IsPeer(ctx context.Context, names ...string) (bool, error) {
	configs, err := s.store.ListIntegrationConfigs(ctx, PeerIntakeAdapterType)
	if err != nil {
		return false, err
	}
	for _, c := range configs {
		peers, err := parsePeerIntakeConfig(c.Config)
		if err != nil {
			return false, fmt.Errorf("instance %s: %w", c.InstanceID, err)
		}
		if slices.ContainsFunc(peers, func(p PeerMapping) bool { return slices.Contains(names, p.Principal) }) {
			return true, nil
		}
	}
	return false, nil
}

// SubmitPeerIntake records what a peer hands over, and does nothing else: no item,
// rule, wake, notice or worker. sender is the authenticated principal and peer its
// entry now. created is false for a replay.
func (s *Service) SubmitPeerIntake(ctx context.Context, instanceID, sender string, peer *PeerMapping, sub domain.PeerSubmission) (in *domain.PeerIntake, created bool, err error) {
	if err := sub.Validate(); err != nil {
		return nil, false, err
	}
	digest := sub.PayloadSHA256()
	in, created, err = s.store.CreatePeerIntake(ctx, &domain.PeerIntake{
		ID: newID("pin"), InstanceID: instanceID, SenderPrincipal: sender, SourceFortID: peer.SourceFortID, TargetFortID: s.fortID,
		Submission: sub, PayloadSHA256: digest, ReceivedAt: domain.NormalizeTimestamp(time.Now()),
	})
	if err != nil {
		return nil, false, err
	}
	if in.SourceFortID != peer.SourceFortID || in.PayloadSHA256 != digest {
		return nil, false, domain.ErrPeerIntakeConflict
	}
	if created {
		s.recordAudit(ctx, &domain.WorkflowInstance{ID: instanceID}, domain.AuditEvent{
			Type: domain.AuditEventPeerIntakeReceived, AgentID: sender, WorkflowID: instanceID,
			Payload: mustMarshalJSON(map[string]any{"intake_id": in.ID, "handoff_id": sub.HandoffID, "source_fort_id": in.SourceFortID, "payload_sha256": digest}),
		})
		return in, true, nil
	}
	return s.refreshPeerIntake(ctx, in), false, nil
}

// PeerIntakeReceipt returns the sender's own intake, or ErrNotFound, also when the
// sender stands for another fort now.
func (s *Service) PeerIntakeReceipt(ctx context.Context, instanceID, sender string, peer *PeerMapping, handoffID string) (*domain.PeerIntake, error) {
	in, err := s.store.GetPeerIntakeByHandoff(ctx, sender, instanceID, handoffID)
	if err != nil {
		return nil, err
	}
	if in.SourceFortID != peer.SourceFortID {
		return nil, fmt.Errorf("%w: peer intake", domain.ErrNotFound)
	}
	return s.refreshPeerIntake(ctx, in), nil
}

// ListPeerIntakes lists the intakes of an instance.
func (s *Service) ListPeerIntakes(ctx context.Context, f domain.PeerIntakeFilter) ([]*domain.PeerIntake, error) {
	list, err := s.store.ListPeerIntakes(ctx, f)
	for i := range list {
		list[i] = s.refreshPeerIntake(ctx, list[i])
	}
	return list, err
}

// peerProgress is the coarse state of an accepted intake whose item is at stepID.
func peerProgress(tmpl *domain.WorkflowTemplate, stepID string) domain.PeerIntakeState {
	switch {
	case isTerminalStep(tmpl, stepID):
		return domain.PeerIntakeResolved
	case isReviewStep(tmpl, stepID):
		return domain.PeerIntakeInReview
	}
	return domain.PeerIntakeInProgress
}

// peerItemMoved updates the intake that item came from, if there is one, after
// item entered its step. A failure is made up for when the intake is read.
func (s *Service) peerItemMoved(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem) {
	ctx = context.WithoutCancel(ctx)
	in, err := s.store.GetPeerIntakeByWorkItem(ctx, item.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return
	}
	if err == nil {
		if to := peerProgress(tmpl, item.CurrentStepID); to != in.State {
			err = s.store.SetPeerIntakeProgress(ctx, in.ID, in.State, to, domain.NormalizeTimestamp(time.Now()))
		}
	}
	if err != nil {
		log.Warn("the state of a peer intake was not updated; it is when it is read", "work_item", item.ID, "err", err)
	}
}

// refreshPeerIntake brings the state of an accepted intake in line with its item,
// in case Flow stopped between the move and peerItemMoved. An item that never
// moved, or is deleted, changes nothing.
func (s *Service) refreshPeerIntake(ctx context.Context, in *domain.PeerIntake) *domain.PeerIntake {
	if in.WorkItemID == "" {
		return in
	}
	item, err := s.store.GetWorkItem(ctx, in.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return in
	}
	var tmpl *domain.WorkflowTemplate
	if err == nil {
		tmpl, err = s.itemTemplate(ctx, item)
	}
	if err == nil && peerProgress(tmpl, item.CurrentStepID) == in.State {
		return in
	}
	if err == nil && in.State == domain.PeerIntakeAccepted {
		var history []*domain.TransitionHistory
		if history, err = s.store.GetTransitionHistory(ctx, item.ID); err == nil && len(history) == 0 {
			return in // still where it was created
		}
	}
	if err == nil {
		s.peerItemMoved(ctx, tmpl, item)
		var now *domain.PeerIntake
		if now, err = s.store.GetPeerIntake(ctx, in.InstanceID, in.ID); err == nil {
			return now
		}
	}
	log.Warn("the state of a peer intake may be old", "intake", in.ID, "err", err)
	return in
}

// PeerDecision is a request of this fort to accept or decline an intake.
type PeerDecision struct {
	InstanceID, IntakeID string
	// By and Kind name the authenticated caller.
	By, Kind string
	// PublicNote is for a decline.
	PublicNote string
	// The rest is for an accept.
	ImportID    string
	Priority    domain.Priority
	MilestoneID string
	Bucket      domain.Bucket
	// CheckMilestone refuses a milestone that the caller may not use.
	CheckMilestone func(ctx context.Context) error
}

// DeclinePeerIntake declines an intake. Repeating it with the same note gives the
// stored decision.
func (s *Service) DeclinePeerIntake(ctx context.Context, req PeerDecision) (*domain.PeerIntake, error) {
	if utf8.RuneCountInString(req.PublicNote) > 1000 || !domain.CleanPeerText(req.PublicNote, true) {
		return nil, fmt.Errorf("%w: public_note is not valid", domain.ErrValidation)
	}
	err := s.store.DeclinePeerIntake(ctx, &domain.PeerIntakeDecision{
		IntakeID: req.IntakeID, By: req.By, ByKind: req.Kind, At: domain.NormalizeTimestamp(time.Now()), PublicNote: req.PublicNote,
	})
	made := err == nil
	if err != nil && !errors.Is(err, domain.ErrPeerIntakeDecided) {
		return nil, err
	}
	in, err := s.store.GetPeerIntake(ctx, req.InstanceID, req.IntakeID)
	if err != nil {
		return nil, err
	}
	if in.State != domain.PeerIntakeDeclined || in.PublicNote != req.PublicNote {
		return nil, domain.ErrPeerIntakeDecided
	}
	if made {
		s.auditPeerDecision(ctx, domain.AuditEventPeerIntakeDeclined, in)
	}
	return in, nil
}

func (s *Service) auditPeerDecision(ctx context.Context, typ domain.AuditEventType, in *domain.PeerIntake) {
	payload := map[string]any{"intake_id": in.ID, "handoff_id": in.Submission.HandoffID, "source_fort_id": in.SourceFortID, "sender": in.SenderPrincipal}
	if in.WorkItemID != "" {
		payload["work_item_id"] = in.WorkItemID
	}
	if in.Binding != nil {
		payload["revision"] = in.Binding.PeerRevision
	}
	s.recordAudit(context.WithoutCancel(ctx), &domain.WorkflowInstance{ID: in.InstanceID}, domain.AuditEvent{
		Type: typ, AgentID: in.DecidedBy, WorkflowID: in.InstanceID, Payload: mustMarshalJSON(payload),
	})
}

// AcceptPeerIntake accepts an intake and creates its one local item, in one
// transaction. It starts nothing: no rule, wake, notice or worker. Repeating it
// gives the stored decision. The item is nil if it was deleted since.
func (s *Service) AcceptPeerIntake(ctx context.Context, req PeerDecision) (*domain.PeerIntake, *domain.WorkItem, error) {
	bad := func(field string) error { return fmt.Errorf("%w: %s is not valid", domain.ErrValidation, field) }
	in, err := s.store.GetPeerIntake(ctx, req.InstanceID, req.IntakeID)
	if err != nil {
		return nil, nil, err
	}
	fix := in.Submission.Kind == domain.PeerIntakeFixOffer
	switch {
	case fix && !domain.ValidPeerID(req.ImportID), !fix && req.ImportID != "":
		return nil, nil, bad("import_id")
	case !slices.Contains([]domain.Priority{"", domain.PriorityCritical, domain.PriorityHigh, domain.PriorityNormal, domain.PriorityLow}, req.Priority):
		return nil, nil, bad("priority")
	case req.Bucket != "" && !domain.ValidBucket(req.Bucket):
		return nil, nil, bad("bucket")
	}
	if in.State != domain.PeerIntakePending {
		return s.acceptedBefore(ctx, req)
	}
	if req.CheckMilestone != nil {
		if err := req.CheckMilestone(ctx); err != nil {
			return nil, nil, err
		}
	}
	inst, err := s.store.GetInstance(ctx, in.InstanceID)
	if err != nil {
		return nil, nil, err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, nil, err
	}
	step := firstStep(tmpl)
	var binding *domain.PeerRevisionBinding
	if fix {
		if step, err = fixReviewStep(tmpl, inst); err != nil {
			return nil, nil, err
		}
		rev, err := s.quarantinedRevision(ctx, inst, in, req.ImportID)
		if err != nil {
			return nil, nil, err
		}
		binding = &domain.PeerRevisionBinding{PeerRevision: *rev}
	}
	if step == nil {
		return nil, nil, fmt.Errorf("%w: it has no steps", domain.ErrPeerTemplateUnsupported)
	}

	now := domain.NormalizeTimestamp(time.Now())
	if binding != nil {
		binding.BoundAt = now
	}
	item := &domain.WorkItem{
		ID: newID("wi"), InstanceID: in.InstanceID, Title: in.Submission.Title, Description: in.Submission.Summary, CurrentStepID: step.ID,
		Priority: cmp.Or(req.Priority, domain.PriorityNormal), MilestoneID: req.MilestoneID, Bucket: cmp.Or(req.Bucket, domain.BucketBacklog),
		CreatedAt: now, UpdatedAt: now,
	}
	err = s.store.AcceptPeerIntake(ctx, &domain.PeerIntakeDecision{IntakeID: in.ID, By: req.By, ByKind: req.Kind, At: now, Item: item, Binding: binding})
	switch {
	case errors.Is(err, domain.ErrPeerIntakeDecided):
		return s.acceptedBefore(ctx, req)
	case errors.Is(err, domain.ErrNotFound): // the milestone, never the intake
		return nil, nil, bad("milestone_id")
	case err != nil:
		return nil, nil, err
	}
	in, item, err = s.acceptedBefore(ctx, req)
	if err == nil {
		s.auditPeerDecision(ctx, domain.AuditEventPeerIntakeAccepted, in)
	}
	return in, item, err
}

// acceptedBefore returns the stored accept, if req repeats it.
func (s *Service) acceptedBefore(ctx context.Context, req PeerDecision) (*domain.PeerIntake, *domain.WorkItem, error) {
	in, err := s.store.GetPeerIntake(ctx, req.InstanceID, req.IntakeID)
	if err != nil {
		return nil, nil, err
	}
	importID := ""
	if in.Binding != nil {
		importID = in.Binding.ImportID
	}
	if in.WorkItemID == "" || importID != req.ImportID {
		return nil, nil, domain.ErrPeerIntakeDecided
	}
	in = s.refreshPeerIntake(ctx, in)
	item, err := s.store.GetWorkItem(ctx, in.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return in, nil, nil
	}
	return in, item, err
}

// quarantinedRevision reads the import from the local Combine and checks every
// field of it against the offer, the repository and both mappings. The list of
// peers is read after Combine answered, so a change meanwhile counts.
func (s *Service) quarantinedRevision(ctx context.Context, inst *domain.WorkflowInstance, in *domain.PeerIntake, importID string) (*domain.PeerRevision, error) {
	repo := CombineRepo(inst)
	if s.peerRevisions == nil || repo == "" {
		return nil, fmt.Errorf("%w: the instance has no Combine repository, or Flow no Combine", domain.ErrCombineUnavailable)
	}
	repoID, err := s.peerRevisions.RepoID(ctx, repo)
	if err != nil {
		return nil, err
	}
	r, err := s.peerRevisions.RevisionImport(ctx, repo, importID)
	if err != nil {
		return nil, err
	}
	if r.Status != domain.RevisionImportQuarantined {
		return nil, domain.ErrRevisionNotQuarantined
	}
	if inst, err = s.store.GetInstance(ctx, inst.ID); err != nil {
		return nil, err
	}
	peer, err := findPeer(inst, in.SenderPrincipal)
	if err != nil {
		return nil, err
	}
	if peer == nil {
		peer = &PeerMapping{} // nothing matches it
	}
	offer := in.Submission.Offer
	if offer == nil {
		return nil, fmt.Errorf("peer intake %s has no offer", in.ID)
	}
	var wrong []string
	check := func(field string, ok bool) {
		if !ok {
			wrong = append(wrong, field)
		}
	}
	is := func(got string, want ...string) bool {
		return got != "" && !slices.ContainsFunc(want, func(w string) bool { return w != got })
	}
	check("import_id", is(r.ImportID, importID))
	check("source_fort_id", is(r.SourceFortID, in.SourceFortID, peer.SourceFortID))
	check("target_fort_id", is(r.TargetFortID, in.TargetFortID, s.fortID))
	check("source_repo_id", is(r.SourceRepoID, offer.SourceRepoID))
	check("target_repo_id", is(r.TargetRepoID, offer.TargetRepoID, repoID))
	check("offer_id", is(r.OfferID, offer.OfferID))
	check("peer_principal", is(r.PeerPrincipal, peer.CombineFetchPeerPrincipal))
	check("base_sha", is(r.BaseSHA, offer.BaseSHA))
	check("head_sha", is(r.HeadSHA, offer.HeadSHA))
	check("head_tree_sha", domain.CommitSHA1(r.HeadTreeSHA))
	check("bundle_sha256", is(r.BundleSHA256, offer.BundleSHA256))
	check("quarantine_ref", r.QuarantineRef != "")
	if len(wrong) > 0 {
		return nil, &domain.RevisionImportMismatchError{Fields: wrong}
	}
	return &r.PeerRevision, nil
}

// peerReviewStepKey is the key of the step that a fix offer is placed at.
const peerReviewStepKey = "local_review"

// fixReviewStep returns the review step for fix offers, if the template supports
// them: the step does no work by itself, and every way from it to a publication
// goes through a configured gate for the revision.
func fixReviewStep(tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance) (*domain.Step, error) {
	no := func(why string) (*domain.Step, error) {
		return nil, fmt.Errorf("%w: %s", domain.ErrPeerTemplateUnsupported, why)
	}
	i := slices.IndexFunc(tmpl.Steps, func(st domain.Step) bool { return st.Key == peerReviewStepKey })
	if i < 0 {
		return no("it has no step " + peerReviewStepKey)
	}
	review := &tmpl.Steps[i]
	cfg, _ := runtimeConfig(inst)
	switch {
	case review.Type != domain.StepTypeTask:
		return no("the review step is not a task")
	case slices.Contains(autoStartWorkerSteps(cfg), review.Key):
		return no("the review step has a worker")
	case review.TimedWake != nil:
		return no("the review step has a timed wake")
	}
	gated := false
	seen := map[string]bool{review.ID: true}
	for todo := []string{review.ID}; len(todo) > 0; todo = todo[1:] {
		if isPeerGate(findStep(tmpl, todo[0])) {
			gated = true
			continue
		}
		for _, tr := range tmpl.Transitions {
			if tr.FromStepID != todo[0] {
				continue
			}
			if transitionPublishes(tmpl, tr.ID) {
				return no("a way to publish goes around the gate for the revision")
			}
			if !seen[tr.ToStepID] {
				seen[tr.ToStepID] = true
				todo = append(todo, tr.ToStepID)
			}
		}
	}
	if !gated {
		return no("no configured gate approves the revision")
	}
	return review, nil
}

// isPeerGate reports whether step is a gate where somebody has to approve the
// revision.
func isPeerGate(step *domain.Step) bool {
	cfg := stepSubject(step)
	return cfg != nil && cfg.Kind == domain.GateKindPeerRevision && step.Approval.ApproverRoleID != "" && step.Approval.RequiredApprovers >= 1
}

// hookPublishes reports whether a hook takes a revision out of review: to an
// upstream, into the trunk, into a release or into a Nexus job that builds it.
func hookPublishes(h domain.IntegrationHook) bool {
	switch h.Action {
	case "publish_branch", "open_pr", "merge_pr", domain.HookActionPromoteRelease, "submit_job":
		return true
	}
	return false
}

func transitionPublishes(tmpl *domain.WorkflowTemplate, transitionID string) bool {
	return slices.ContainsFunc(tmpl.IntegrationHooks, func(h domain.IntegrationHook) bool {
		return h.TransitionID == transitionID && hookPublishes(h)
	})
}

// peerBinding returns the revision that an item was accepted for, or nil if it
// doesn't come from a fix offer.
func (s *Service) peerBinding(ctx context.Context, itemID string) (*domain.PeerRevisionBinding, error) {
	in, err := s.store.GetPeerIntakeByWorkItem(ctx, itemID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the peer revision of %s: %w", itemID, err)
	}
	return in.Binding, nil
}

// withoutWorker reports whether an item never gets a worker because it is for one
// exact revision of a peer: new commits need a new handoff. When that can't be
// told, it gets none either.
func (s *Service) withoutWorker(ctx context.Context, itemID string) bool {
	b, err := s.peerBinding(ctx, itemID)
	if err != nil {
		log.Warn("no worker started: can't tell whether the item is a fix offer", "work_item", itemID, "err", err)
	}
	return b != nil || err != nil
}

// fromPeer reports whether an item comes from an intake. Its text is another
// fort's, so it never starts automatically: someone of this fort triages it and
// moves it on. When that can't be told, it doesn't start now either.
func (s *Service) fromPeer(ctx context.Context, itemID string) bool {
	_, err := s.store.GetPeerIntakeByWorkItem(ctx, itemID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		log.Warn("not started: can't tell whether the item is from a peer", "work_item", itemID, "err", err)
	}
	return !errors.Is(err, domain.ErrNotFound)
}

// peerPin is the only thing that may be published for an item that is bound to a
// peer's revision.
type peerPin struct{ repo, branch, head string }

// checkBranch refuses any other branch. A nil pin allows all.
func (p *peerPin) checkBranch(repo, branch string) error {
	if p != nil && (repo != p.repo || branch != p.branch) {
		return revisionMismatch("%s/%s is not the review branch %s/%s", repo, branch, p.repo, p.branch)
	}
	return nil
}

// checkUpstream refuses to push to an upstream branch with another name, such as the
// trunk: the approval doesn't show where the revision goes. A nil pin allows all.
func (p *peerPin) checkUpstream(branch string) error {
	if p != nil && branch != p.branch {
		return revisionMismatch("upstream_branch is %q, but the approval is only for the review branch %q. Clear the field", branch, p.branch)
	}
	return nil
}

// checkHead refuses any other commit. A nil pin allows all.
func (p *peerPin) checkHead(commit string) error {
	if p != nil && normalizeSHA(commit) != p.head {
		return revisionMismatch("the commit is %q, not the approved %s", commit, p.head)
	}
	return nil
}

// checkPublication refuses to publish anything but the pinned commit to its review
// branch, and never lets it start the default branch, whatever that is called. A
// nil pin allows all.
func (p *peerPin) checkPublication(a domain.PublicationApproval) error {
	switch {
	case p == nil:
		return nil
	case a.CreateDefaultBranch:
		return errPeerFirstCommit()
	case a.HeadBranch != p.branch:
		return revisionMismatch("the publication is to %q, but the approval is only for the review branch %q", a.HeadBranch, p.branch)
	}
	return p.checkHead(a.HeadSHA)
}

func errPeerFirstCommit() error {
	return revisionMismatch("the approval is only for the review branch, so first_commit can't start the default branch with it")
}

func revisionMismatch(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrRevisionMismatch, fmt.Sprintf(format, args...))
}

// checkPeerRevision is the revision check: it reads the receipt and the tip of its
// review branch from Combine now, and compares them with the binding.
func (s *Service) checkPeerRevision(ctx context.Context, inst *domain.WorkflowInstance, b *domain.PeerRevisionBinding) (*peerPin, error) {
	repo := CombineRepo(inst)
	if s.peerRevisions == nil || repo == "" {
		return nil, fmt.Errorf("%w: the instance has no Combine repository, or Flow no Combine", domain.ErrCombineUnavailable)
	}
	r, err := s.peerRevisions.RevisionImport(ctx, repo, b.ImportID)
	if errors.Is(err, domain.ErrRevisionImportNotFound) {
		return nil, revisionMismatch("Combine has no import %s any more", b.ImportID)
	}
	if err != nil {
		return nil, err
	}
	switch {
	case r.PeerRevision != b.PeerRevision:
		return nil, revisionMismatch("the import %s is not the accepted one", b.ImportID)
	case r.Status != domain.RevisionImportPromoted || r.PromotedBranch == "":
		return nil, revisionMismatch("the import %s is not on a review branch. Someone has to promote it in Combine first", b.ImportID)
	}
	tip, err := s.peerRevisions.ReviewBranchTip(ctx, repo, r.PromotedBranch)
	if err != nil {
		return nil, err
	}
	if tip != b.HeadSHA {
		return nil, revisionMismatch("the review branch %q is at %q, not at %s", r.PromotedBranch, tip, b.HeadSHA)
	}
	return &peerPin{repo: repo, branch: r.PromotedBranch, head: b.HeadSHA}, nil
}

// peerSubject is what approvals of item are for at a gate for a peer's revision.
func (s *Service) peerSubject(ctx context.Context, item *domain.WorkItem) (*domain.GateSubject, error) {
	b, err := s.peerBinding(ctx, item.ID)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, subjectRefused("this gate is only for accepted fix offers of other forts")
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return nil, err
	}
	if _, err := s.checkPeerRevision(ctx, inst, b); err != nil {
		return nil, err
	}
	return b.Subject(), nil
}

// checkPeerPublish makes the revision check, and requires the approval, right
// before something of item is published. It returns nil for an item that isn't
// bound to a peer's revision.
func (s *Service) checkPeerPublish(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem) (*peerPin, error) {
	b, err := s.peerBinding(ctx, item.ID)
	if b == nil || err != nil {
		return nil, err
	}
	approved, err := s.peerRevisionApproved(ctx, tmpl, item, b.Subject().Digest)
	if err != nil {
		return nil, err
	}
	if !approved {
		return nil, revisionMismatch("no gate approved exactly this revision")
	}
	return s.checkPeerRevision(ctx, inst, b)
}

// CheckPeerPublication makes the same check for a publication of an item that is
// finished later, and requires that a, its stored approval, is for the review
// branch. It allows items that aren't bound to a peer's revision.
func (s *Service) CheckPeerPublication(ctx context.Context, workItemID string, a domain.PublicationApproval) error {
	b, err := s.peerBinding(ctx, workItemID)
	if b == nil || err != nil {
		return err
	}
	item, err := s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return err
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return err
	}
	pin, err := s.checkPeerPublish(ctx, tmpl, inst, item)
	if err != nil {
		return err
	}
	return pin.checkPublication(a)
}

// peerRevisionApproved reports whether the last visit to a gate for the revision
// has the approvals that the gate needs, for the subject with digest.
func (s *Service) peerRevisionApproved(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem, digest string) (bool, error) {
	for i := range tmpl.Steps {
		gate := &tmpl.Steps[i]
		if !isPeerGate(gate) {
			continue
		}
		g, err := s.store.LatestGateSubject(ctx, item.ID, gate.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if g.Kind != domain.GateKindPeerRevision || g.Digest != digest || g.ComputeDigest() != digest {
			continue
		}
		list, err := s.store.ListApprovals(ctx, item.ID, gate.ID)
		if err == nil {
			list, err = s.subjectApprovals(ctx, gate, item, list)
		}
		if err != nil {
			return false, err
		}
		yes, no := 0, 0
		for _, a := range list {
			switch {
			case a.Decision != domain.ApprovalDecisionApproved:
				no++
			case a.SubjectDigest == digest:
				yes++
			}
		}
		if yes >= gate.Approval.RequiredApprovers && (gate.Approval.Mode != domain.ApprovalModeUnanimous || no == 0) {
			return true, nil
		}
	}
	return false, nil
}

// pinPeerPublish runs checkPeerPublish for the hooks of a transition. It points a
// bound item at its review branch, whatever its fields said, and pins ov to it.
func (s *Service) pinPeerPublish(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, transitionID string, ov *hookOverrides) error {
	pin, err := s.checkPeerPublish(ctx, tmpl, inst, item)
	if err != nil {
		s.refusePeerPublish(ctx, inst, item, transitionID, ov.actor, err)
		return err
	}
	ov.peer = pin
	if pin == nil || stringField(item.Fields, "combine_repo") == pin.repo && stringField(item.Fields, "combine_branch") == pin.branch {
		return nil
	}
	fields := decodeFieldsMap(item.Fields)
	fields["combine_repo"], fields["combine_branch"] = pin.repo, pin.branch
	return s.saveItemFields(ctx, item, fields)
}

// refusePeerPublish records why nothing of a bound item was published.
func (s *Service) refusePeerPublish(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, transitionID, actor string, err error) {
	log.Warn("nothing published: the peer revision check failed", "work_item", item.ID, "transition", transitionID, "err", err)
	s.recordHookError(ctx, item, err)
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventPeerRevisionRefused, AgentID: actor, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "transition_id": transitionID, "error": err.Error()}),
	})
}
