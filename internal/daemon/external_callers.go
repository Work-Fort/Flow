// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"slices"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// externalEditStore marks the work items that callers of an additional OIDC
// issuer create or change, whatever path they take (REST, MCP). It marks first,
// so that no change goes unmarked.
type externalEditStore struct{ domain.Store }

func (s *externalEditStore) mark(ctx context.Context, id string) error {
	if !externalCaller(ctx) {
		return nil
	}
	return s.MarkExternalEdit(ctx, id)
}

func (s *externalEditStore) CreateWorkItem(ctx context.Context, w *domain.WorkItem) error {
	if err := s.mark(ctx, w.ID); err != nil {
		return err
	}
	return s.Store.CreateWorkItem(ctx, w)
}

func (s *externalEditStore) CreatePlacedWorkItem(ctx context.Context, w *domain.WorkItem, p *domain.WorkItemPlacement) error {
	if err := s.mark(ctx, w.ID); err != nil {
		return err
	}
	return s.Store.CreatePlacedWorkItem(ctx, w, p)
}

// AcceptPeerIntake marks the new item whoever accepts it: its text is another fort's.
func (s *externalEditStore) AcceptPeerIntake(ctx context.Context, d *domain.PeerIntakeDecision) error {
	if err := s.MarkExternalEdit(ctx, d.Item.ID); err != nil {
		return err
	}
	return s.Store.AcceptPeerIntake(ctx, d)
}

func (s *externalEditStore) UpdateWorkItem(ctx context.Context, w *domain.WorkItem) error {
	if err := s.mark(ctx, w.ID); err != nil {
		return err
	}
	return s.Store.UpdateWorkItem(ctx, w)
}

func (s *externalEditStore) PatchWorkItem(ctx context.Context, id string, p *domain.WorkItemPatch) (*domain.WorkItem, error) {
	if err := s.mark(ctx, id); err != nil {
		return nil, err
	}
	return s.Store.PatchWorkItem(ctx, id, p)
}

// externalCallers implements workflow.ExternalCallers.
type externalCallers struct{ authz *AuthzService }

func (externalCallers) Calling(ctx context.Context) bool { return externalCaller(ctx) }

// OwnsName also counts a name that Hive's directory does not show to be
// internal, while usernames of an additional issuer have no prefix.
func (e externalCallers) OwnsName(ctx context.Context, name string) bool {
	if e.authz.isExternalName(name) || !e.authz.unprefixedUsernames() {
		return e.authz.isExternalName(name)
	}
	return e.authz.handleOwner(ctx, e.authz.principals, name).external
}

// CanWrite errs on the side of true when the policy or project is unknown.
func (e externalCallers) CanWrite(ctx context.Context, inst *domain.WorkflowInstance) (bool, error) {
	if len(e.authz.external) == 0 {
		return false, nil
	}
	pol := e.authz.current()
	if pol == nil {
		return true, nil
	}
	target := policy.ProjectRef{}
	if inst.ProjectID != "" {
		p, err := e.authz.store.GetProject(ctx, inst.ProjectID)
		if err != nil {
			return false, err
		}
		target = policy.RefOf(p)
	}
	target = target.In(inst)
	return slices.ContainsFunc(e.authz.external, func(n flowauth.Namespace) bool {
		return pol.MayGrant(n, policy.CapWorkItemCreate, target)
	}), nil
}
