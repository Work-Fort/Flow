// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
)

// createOnce checks the idempotency key of a request to create an item in an
// instance. It returns nil for both without a key, and the item that the same
// request already created, if any. Call it before checking anything that can
// change, such as milestones: a retry must find its item regardless. Its errors
// are Huma's.
func createOnce(ctx context.Context, store domain.Store, instanceID, key string, req domain.NewWorkItemRequest) (*domain.CreateOnce, *domain.WorkItem, error) {
	if key == "" {
		return nil, nil, nil
	}
	if err := domain.ValidateIdempotencyKey(key); err != nil {
		return nil, nil, huma.Error400BadRequest(err.Error())
	}
	hash, err := req.Hash()
	if err != nil { // bad tags or fields, as without a key
		return nil, nil, huma.Error422UnprocessableEntity(err.Error())
	}
	once := &domain.CreateOnce{Principal: domain.PreferencePrincipal(callerID(ctx)), Key: key, RequestHash: hash}
	id, err := store.WorkItemCreatedOnce(ctx, instanceID, once)
	if errors.Is(err, domain.ErrNotFound) {
		return once, nil, nil
	}
	if err != nil {
		return nil, nil, mapDomainErr(err)
	}
	w, err := store.GetWorkItem(ctx, id)
	return once, w, mapDomainErr(err)
}

// createItem stores w. It returns true, and the item that is there already, when
// the same request with the same idempotency key was faster.
func createItem(ctx context.Context, store domain.Store, w *domain.WorkItem, p *domain.WorkItemPlacement) (*domain.WorkItem, bool, error) {
	err := store.CreatePlacedWorkItem(ctx, w, p)
	var before *domain.AlreadyCreatedError
	if errors.As(err, &before) {
		w, err = store.GetWorkItem(ctx, before.WorkItemID)
		return w, true, err
	}
	return w, false, err
}
