// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"

	"github.com/Work-Fort/Flow/internal/domain"
)

// outsideAttachmentRefused is why a rule does not copy a Sharkfin attachment:
// Flow would read it with its own Sharkfin identity, which sees channels that
// outside callers may not.
const outsideAttachmentRefused = "the Sharkfin attachment ID comes from text that outside accounts can write; use item_attachment_ids instead"

// ExternalCallers knows the callers of additional sign-in issuers, such as
// outside testers.
type ExternalCallers interface {
	// Calling reports whether such a caller made the request of ctx.
	Calling(ctx context.Context) bool
	// OwnsName reports whether name belongs to such a caller.
	OwnsName(ctx context.Context, name string) bool
	// CanWrite reports whether such a caller may write items of inst.
	CanWrite(ctx context.Context, inst *domain.WorkflowInstance) (bool, error)
}

// WithExternalCallers sets who the outside callers are; nil means there are
// none. Set it before serving. Returns s for chaining.
func (s *Service) WithExternalCallers(e ExternalCallers) *Service {
	s.external = e
	return s
}

// externalResponderKey marks a context that applies an outside person's answer
// to a gate card.
type externalResponderKey struct{}

// ruleOwnScope is the part of a rule's scope that the rule itself sets.
func ruleOwnScope(scope map[string]any) map[string]any {
	own := map[string]any{}
	vars, _ := scope["vars"].(map[string]any)
	for k, v := range vars {
		own[k] = v
	}
	for _, k := range []string{"vars", "instance", "rule"} {
		own[k] = scope[k]
	}
	return own
}

// usesOutsideText reports whether what templates render to depends on an item
// or event that an outside caller may have written. Text of the rule itself,
// its vars included, never counts. Webhooks, hooks and chat answers write items
// too, so in an instance that outside callers can write to every item counts.
func (s *Service) usesOutsideText(ctx context.Context, inst *domain.WorkflowInstance, st *ruleRunState, templates []string) (bool, error) {
	own, dependent := ruleOwnScope(st.scope), false
	for _, t := range templates {
		dependent = dependent || domain.RenderRuleTemplate(t, st.scope) != domain.RenderRuleTemplate(t, own)
	}
	if !dependent {
		return false, nil
	}
	if answered, _ := ctx.Value(externalResponderKey{}).(bool); answered || s.external != nil && s.external.Calling(ctx) {
		return true, nil
	}
	var items []*domain.WorkItem
	for _, w := range []*domain.WorkItem{st.source, st.created} {
		if w != nil {
			items = append(items, w)
		}
	}
	// item.unblocked also shows the title of the item that was in the way.
	if id, _ := st.scope["blocker"].(string); id != "" {
		w, err := s.store.GetWorkItem(ctx, id)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return false, err
		}
		if w != nil {
			items = append(items, w)
		}
	}
	instances := map[string]*domain.WorkflowInstance{inst.ID: inst}
	for _, w := range items {
		if marked, err := s.store.ExternallyEdited(ctx, w.ID); err != nil || marked {
			return marked, err
		}
		if instances[w.InstanceID] == nil {
			other, err := s.store.GetInstance(ctx, w.InstanceID)
			if err != nil {
				return false, err
			}
			instances[w.InstanceID] = other
		}
	}
	if s.external == nil {
		return false, nil
	}
	for _, i := range instances {
		if can, err := s.external.CanWrite(ctx, i); err != nil || can {
			return can, err
		}
	}
	return false, nil
}

// markOutsideText marks the item with itemID, before a rule writes what
// templates render to into it, when that is outside text: rules of the item's
// own instance then refuse it as well.
func (s *Service) markOutsideText(ctx context.Context, inst *domain.WorkflowInstance, st *ruleRunState, itemID string, templates []string) error {
	outside, err := s.usesOutsideText(ctx, inst, st, templates)
	if err != nil || !outside {
		return err
	}
	return s.store.MarkExternalEdit(ctx, itemID)
}
