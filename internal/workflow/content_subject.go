// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// maxContentDetails caps the attachments that a content subject lists by name.
// Its ref covers all of them.
const maxContentDetails = 20

// contentSubject is the subject of domain.GateKindWorkItemContent: the item's
// description and attachments as they are now.
func (s *Service) contentSubject(ctx context.Context, item *domain.WorkItem) (*domain.GateSubject, error) {
	list, err := s.store.ListWorkItemAttachments(ctx, item.ID)
	if err != nil {
		return nil, fmt.Errorf("list the attachments to approve: %w", err)
	}
	list = slices.SortedFunc(slices.Values(list), func(a, b *domain.WorkItemAttachment) int { return strings.Compare(a.ID, b.ID) })
	type file struct {
		ID       string `json:"id"`
		Filename string `json:"filename"`
		SHA256   string `json:"sha256"`
		Size     int64  `json:"size"`
	}
	content := struct {
		Description string `json:"description"`
		Attachments []file `json:"attachments"`
	}{Description: item.Description, Attachments: []file{}}
	g := &domain.GateSubject{Details: []domain.GateSubjectDetail{
		{Key: "description", Label: "Description", Value: cleanText(item.Description, 300)}}}
	for i, a := range list {
		content.Attachments = append(content.Attachments, file{a.ID, a.Filename, a.SHA256, a.SizeBytes})
		if i < maxContentDetails {
			g.Details = append(g.Details, domain.GateSubjectDetail{Key: a.ID, Label: "Attachment", Value: fmt.Sprintf("%s (%d bytes)", cleanText(a.Filename, 200), a.SizeBytes)})
		}
	}
	if more := len(list) - maxContentDetails; more > 0 {
		g.Details = append(g.Details, domain.GateSubjectDetail{Key: "more", Label: "More attachments", Value: fmt.Sprint(more)})
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	g.Ref = "sha256:" + hex.EncodeToString(sum[:])
	return g, nil
}

// subjectChanged reports whether item is no longer what subject, saved at gate,
// says. Only what Flow reads from the item itself is compared: the content, and
// actions spelled out with its fields.
func (s *Service) subjectChanged(ctx context.Context, gate *domain.Step, subject *domain.GateSubject, item *domain.WorkItem) (bool, error) {
	cfg := stepSubject(gate)
	if cfg == nil || cfg.Kind != subject.Kind {
		return false, nil
	}
	if cfg.Kind != domain.GateKindWorkItemContent && (len(cfg.Params) > 0 || cfg.Kind == domain.GateKindPeerRevision || cfg.Kind == domain.GateKindCeremony) {
		return false, nil
	}
	now, err := s.resolveSubjectConfig(ctx, cfg, item)
	if errors.Is(err, domain.ErrGateSubjectRefused) {
		return true, nil // a field it needs is gone
	}
	if err != nil {
		return false, err
	}
	now.Kind = cfg.Kind
	return now.ComputeDigest() != subject.Digest, nil
}

// refreshContent saves the item's content again as what its gate approves, if it
// changed since it was saved, and reports whether it did. Approvals of the old
// content no longer count. It returns the subject that now holds.
func (s *Service) refreshContent(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, step *domain.Step, w *domain.WorkItem, subject *domain.GateSubject, actor string) (*domain.GateSubject, bool, error) {
	if subject == nil || subject.Kind != domain.GateKindWorkItemContent {
		return subject, false, nil
	}
	changed, err := s.subjectChanged(ctx, step, subject, w)
	if err != nil || !changed {
		return subject, false, err
	}
	if err := s.reenterGate(ctx, tmpl, inst, w, subject, actor); err != nil {
		return nil, false, err
	}
	subject, err = s.currentSubject(ctx, step, w)
	return subject, true, err
}

// contentEdited runs after an edit of an item, whose state before it was before
// (nil when only its attachments changed). Where the item waits for the approval
// of its content, the approval is now for the new content. Where it was
// approved already, and is no longer what was approved, it goes back to the
// gate's rejection step. The edit itself is done, so a failure is logged; the
// items that wait for the approval are held back either way. It reports whether the
// item was written.
func (s *Service) contentEdited(ctx context.Context, before *domain.WorkItem, itemID, actor string) (moved bool) {
	ctx = context.WithoutCancel(ctx)
	var err error
	// A decision may move the item meanwhile; then look again.
	for range 5 {
		if moved, err = s.invalidateApproval(ctx, before, itemID, actor); err == nil || !errors.Is(err, domain.ErrStaleWrite) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		log.Error("an edited item was not sent back for a new approval", "work_item", itemID, "err", err)
	}
	return moved
}

func (s *Service) invalidateApproval(ctx context.Context, before *domain.WorkItem, itemID, actor string) (written bool, err error) {
	w, err := s.store.GetWorkItem(ctx, itemID)
	if err != nil {
		return written, err
	}
	step, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return written, err
	}
	gates := gatesOf(tmpl, func(st *domain.Step) bool { return stepSubject(st) != nil })
	if len(gates) == 0 {
		return written, nil
	}
	if stepSubject(step) != nil {
		subject, err := s.currentSubject(ctx, step, w)
		if errors.Is(err, domain.ErrGateSubjectRefused) {
			return written, nil
		}
		if err != nil {
			return written, err
		}
		if _, written, err = s.refreshContent(ctx, tmpl, inst, step, w, subject, actor); err != nil {
			return written, err
		}
		s.withdrawStaleGateCards(ctx, inst, step, w, actor)
	}
	history, err := s.store.GetTransitionHistory(ctx, w.ID)
	if err != nil || len(history) == 0 {
		return written, err
	}
	last := history[len(history)-1]
	if last.ToStepID != w.CurrentStepID {
		return written, fmt.Errorf("%w: the move of %s is not recorded yet", domain.ErrStaleWrite, w.ID)
	}
	if finalSteps(tmpl)[w.CurrentStepID] && (closesWithoutPublishing(tmpl, last.TransitionID) || endsUnapproved(tmpl, w.CurrentStepID)) {
		return written, nil
	}
	// The first gate that no longer holds decides how far back the item goes.
	slices.SortFunc(gates, func(a, b *domain.Step) int { return a.Position - b.Position })
	for _, gate := range gates {
		exit := lastExit(history, gate.ID)
		if gate.ID == w.CurrentStepID || exit < 0 || !leftByApproval(tmpl, gate, history, exit) {
			continue
		}
		subject, err := s.store.LatestGateSubject(ctx, w.ID, gate.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return written, err
		}
		changed, err := s.subjectChanged(ctx, gate, subject, w)
		if err != nil {
			return written, err
		}
		if changed || paramsChanged(stepSubject(gate), before, w) {
			return true, s.reopenItem(ctx, tmpl, inst, w, gate, subject, history[exit], actor)
		}
	}
	return written, nil
}

// paramsChanged reports whether an edit changed what a subject is resolved from.
func paramsChanged(cfg *domain.GateSubjectConfig, before, after *domain.WorkItem) bool {
	if before == nil {
		return false
	}
	for _, v := range cfg.Params {
		was, _ := expandSubjectValue(v, before)
		if is, _ := expandSubjectValue(v, after); is != was {
			return true
		}
	}
	return false
}

// reopenItem sends w back to the rejection step of gate, which approved
// something else than w now is, or to the gate itself when it has none.
func (s *Service) reopenItem(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, w *domain.WorkItem, gate *domain.Step, subject *domain.GateSubject, exit *domain.TransitionHistory, actor string) error {
	target, transitionID := gate.Approval.RejectionStepID, exit.TransitionID
	if target == "" || !tmpl.HasStep(target) {
		target = gate.ID
	}
	for _, tr := range tmpl.Transitions {
		if tr.FromStepID == gate.ID && tr.ToStepID == target && !closesWithoutPublishing(tmpl, tr.ID) {
			transitionID = tr.ID
			break
		}
	}
	const reason = "edited after its approval, which no longer holds"
	// What was approved to publish goes before the item moves, as in a rework.
	if w.ApprovedCommit != "" {
		if boolField(w.Fields, "github_pr_merged") {
			empty := ""
			updated, err := s.store.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{ApprovedCommit: &empty})
			if err != nil {
				return err
			}
			*w = *updated
		} else if err := s.resetForRework(ctx, w, firstNonEmpty(normalizeSHA(w.ApprovedCommit), normalizeSHA(stringField(w.Fields, "github_pr_head_sha"))), reason); err != nil {
			return err
		}
	}
	from, at := w.CurrentStepID, domain.NormalizeTimestamp(time.Now())
	if err := s.moveItem(withGateDecision(ctx, gateDecision{actor: actor, overMaxWIP: true}), tmpl, inst, w, target); err != nil {
		return err
	}
	h := &domain.TransitionHistory{ID: newID("th"), WorkItemID: w.ID, FromStepID: from, ToStepID: target, TransitionID: transitionID,
		TriggeredBy: firstNonEmpty(actor, "system:approval-invalidated"), Reason: reason, Timestamp: at}
	if err := s.store.RecordTransition(ctx, h); err != nil {
		return err
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventGateApprovalInvalidated, AgentID: actor, WorkflowID: w.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": w.ID, "gate_step_id": gate.ID, "from_step_id": from, "to_step_id": target,
			"subject_id": subject.ID, "subject_digest": subject.Digest})})
	s.reconcileWorkerMove(tmpl, inst, w, from, target, transitionID)
	s.emitTransitionRuleEvents(ctx, tmpl, inst, w, h)
	s.emitWakeEvents(ctx, tmpl, inst, w, h)
	return nil
}

// checkPatchKeepsSubject refuses the fields an approval sets when they change
// what it approves.
func (s *Service) checkPatchKeepsSubject(ctx context.Context, step *domain.Step, subject *domain.GateSubject, before, after *domain.WorkItem) error {
	if subject == nil {
		return nil
	}
	was, err := s.subjectChanged(ctx, step, subject, before)
	if err != nil {
		return err
	}
	is, err := s.subjectChanged(ctx, step, subject, after)
	if err != nil {
		return err
	}
	if !was && is || paramsChanged(stepSubject(step), before, after) {
		return fmt.Errorf("%w: fields_patch changes what this gate approves", domain.ErrGateSubjectMismatch)
	}
	return nil
}

// subjectText is what a gate card shows of the subject its answer is for.
func subjectText(g *domain.GateSubject) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n%s `%s`\ndigest `%s`", g.Kind, g.Ref, g.Digest)
	for _, d := range g.Details {
		if d.Value != "" {
			fmt.Fprintf(&b, "\n%s: %s", firstNonEmpty(d.Label, d.Key), mdCode(d.Value, 300))
		}
	}
	return b.String()
}

// sortedKeys returns the keys of a set in order.
func sortedKeys(set map[string]bool) []string { return slices.Sorted(maps.Keys(set)) }

type editorKey struct{}

// withEditor names who edits an item, for the record of what the edit ends.
func withEditor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, editorKey{}, actor)
}

func editorFrom(ctx context.Context) string {
	actor, _ := ctx.Value(editorKey{}).(string)
	return actor
}
