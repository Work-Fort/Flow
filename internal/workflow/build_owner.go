// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Nexus trusts the owner Flow names on a job, and the service behind an output
// sink checks that owner's rights. So the owner of a job with an output sink is
// always the authenticated principal who caused the job, as recorded with its
// transition: never anything a job document, template or item field says, and
// never Flow itself.

// jobKey is a key of a job document without its case and underscores, so that
// another spelling of a key is not missed.
func jobKey(k string) string {
	return strings.ToLower(strings.ReplaceAll(k, "_", ""))
}

func docHasSink(doc map[string]json.RawMessage) bool {
	for k, v := range doc {
		if jobKey(k) == "outputsink" && string(v) != "null" {
			return true
		}
	}
	return false
}

func specHasSink(spec json.RawMessage) bool {
	var doc map[string]json.RawMessage
	return json.Unmarshal(spec, &doc) == nil && docHasSink(doc)
}

// withSinkOwner sets the owner of a job document with an output sink to the
// principal who caused rec, whatever the document says, and returns it. It
// refuses a transition that no person or agent caused. Other documents are
// returned as they are.
func withSinkOwner(spec json.RawMessage, rec *domain.TransitionHistory) (json.RawMessage, Approver, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, Approver{}, err
	}
	if !docHasSink(doc) {
		return spec, Approver{}, nil
	}
	owner := Approver{Kind: rec.PrincipalKind, Principal: rec.Principal}
	if err := checkSinkOwner(owner, rec.TriggeredBy); err != nil {
		return nil, Approver{}, err
	}
	for k := range doc {
		if c := jobKey(k); c == "owner" || c == "ownerkind" {
			delete(doc, k)
		}
	}
	// Nexus reads the kind from the prefix and refuses an owner_kind field.
	doc["owner"] = mustMarshalJSON(owner.Kind + ":" + owner.Principal)
	out, err := json.Marshal(doc)
	return out, owner, err
}

func checkSinkOwner(owner Approver, triggeredBy string) error {
	const rule = "the job uploads its outputs, which needs a person or agent as its owner"
	switch {
	case owner.Principal == "":
		return fmt.Errorf("%s, but none is recorded for this transition (made by %q). Rules, schedules and pull requests merged outside Flow cannot start such a job; a person or agent must take the transition", rule, triggeredBy)
	case owner.Kind == ApproverUser || owner.Kind == ApproverAgent:
		return nil
	case owner.Kind == "":
		return fmt.Errorf("%s, but Flow could not tell whether %q is an agent, because Hive's directory was not available", rule, triggeredBy)
	}
	return fmt.Errorf("%s, but %q is neither (%s)", rule, triggeredBy, owner.Kind)
}

// typedOwner is the owner of j as Nexus gets it, or "".
func typedOwner(j *domain.NexusJob) string {
	if j.OwnerKind == "" {
		return ""
	}
	return j.OwnerKind + ":" + j.Owner
}

// auditJobOwner adds the owner Flow named on j to an audit payload.
func auditJobOwner(payload map[string]any, j *domain.NexusJob) map[string]any {
	if j.OwnerKind != "" {
		payload["owner"], payload["owner_kind"] = j.Owner, j.OwnerKind
	}
	return payload
}

// recordMerger saves who is about to merge the item's pull request, or removes
// an earlier record if that is not known.
func (s *Service) recordMerger(ctx context.Context, itemID string, number int64, head string, who Approver) error {
	if who.Principal == "" {
		return s.store.DeletePRMerger(ctx, itemID)
	}
	return s.store.SetPRMerger(ctx, &domain.PRMerger{WorkItemID: itemID, Number: number, Head: head, Kind: who.Kind, Principal: who.Principal})
}

// flowMerger is who had Flow merge pr, or empty if it was merged elsewhere.
func (s *Service) flowMerger(ctx context.Context, itemID string, pr *domain.ForgePullRequest) Approver {
	m, err := s.store.GetPRMerger(ctx, itemID)
	if err != nil {
		if !errors.Is(err, domain.ErrNotFound) {
			log.Warn("could not read who merged a pull request", "work_item", itemID, "err", err)
		}
		return Approver{}
	}
	if m.Number != pr.Number || m.Head == "" || m.Head != normalizeSHA(pr.HeadSHA) {
		return Approver{}
	}
	return Approver{Kind: m.Kind, Principal: m.Principal}
}
