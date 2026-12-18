// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

func registerVocabularyRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	guard := newConfigGuard(store, authz)
	huma.Register(api, huma.Operation{
		OperationID: "list-vocabularies",
		Method:      http.MethodGet,
		Path:        "/v1/vocabularies",
		Summary:     "List vocabularies",
		Tags:        []string{"Vocabularies"},
	}, func(ctx context.Context, input *struct{}) (*VocabularyListOutput, error) {
		if err := requireAuthz(ctx, authz, "vocabulary:read", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		vocs, err := store.ListVocabularies(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]vocabularyResponse, len(vocs))
		for i, v := range vocs {
			resp[i] = vocToResponse(v)
		}
		return &VocabularyListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-vocabulary",
		Method:      http.MethodGet,
		Path:        "/v1/vocabularies/{id}",
		Summary:     "Get a vocabulary by ID",
		Tags:        []string{"Vocabularies"},
	}, func(ctx context.Context, input *IDPathInput) (*VocabularyOutput, error) {
		input.ID = vocabularyIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "vocabulary:read", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		v, err := store.GetVocabulary(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &VocabularyOutput{Body: vocToResponse(v)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "create-vocabulary",
		Method:        http.MethodPost,
		Path:          "/v1/vocabularies",
		Summary:       "Create a vocabulary",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Vocabularies"},
	}, func(ctx context.Context, input *CreateVocabularyInput) (*VocabularyOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapVocabularyWrite, policy.ProjectRef{}); err != nil {
			return nil, err
		}
		if err := guard.create(ctx, input.ConfigApply, domain.ConfigKindVocabulary); err != nil {
			return nil, err
		}
		if err := validKeyOrEmpty(input.Body.Key); err != nil {
			return nil, mapDomainErr(err)
		}
		v := &domain.Vocabulary{
			ID:           NewID("voc"),
			Key:          input.Body.Key,
			Name:         input.Body.Name,
			Description:  input.Body.Description,
			ReleaseEvent: input.Body.ReleaseEvent,
		}
		events, err := vocabularyEvents(v.ID, input.Body.Events)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		v.Events = events
		if err := store.CreateVocabulary(ctx, v); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindVocabulary, v.ID); err != nil {
			return nil, err
		}
		created, err := store.GetVocabulary(ctx, v.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &VocabularyOutput{Body: vocToResponse(created)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-vocabulary",
		Method:      http.MethodPatch,
		Path:        "/v1/vocabularies/{id}",
		Summary:     "Update a vocabulary",
		Description: "Omitted fields are left unchanged; events, when given, replace the vocabulary's events.",
		Tags:        []string{"Vocabularies"},
	}, func(ctx context.Context, input *PatchVocabularyInput) (*VocabularyOutput, error) {
		input.ID = vocabularyIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, policy.CapVocabularyWrite, policy.ProjectRef{}); err != nil {
			return nil, err
		}
		v, err := store.GetVocabulary(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindVocabulary, v.ID, v.Key); err != nil {
			return nil, err
		}
		b := input.Body
		if b.Name != nil {
			if *b.Name == "" {
				return nil, huma.NewError(http.StatusBadRequest, "name must not be empty")
			}
			v.Name = *b.Name
		}
		if b.Key != nil {
			if err := domain.ValidateKey(*b.Key); err != nil {
				return nil, mapDomainErr(err)
			}
			v.Key = *b.Key
		}
		if b.Description != nil {
			v.Description = *b.Description
		}
		if b.ReleaseEvent != nil {
			v.ReleaseEvent = *b.ReleaseEvent
		}
		if b.Events != nil {
			if v.Events, err = vocabularyEvents(v.ID, *b.Events); err != nil {
				return nil, mapDomainErr(err)
			}
		}
		if err := store.UpdateVocabulary(ctx, v); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindVocabulary, v.ID); err != nil {
			return nil, err
		}
		updated, err := store.GetVocabulary(ctx, v.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &VocabularyOutput{Body: vocToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-vocabulary",
		Method:        http.MethodDelete,
		Path:          "/v1/vocabularies/{id}",
		Summary:       "Delete a vocabulary no project uses",
		Description:   "Refused with 409 while a project uses the vocabulary.",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Vocabularies"},
	}, func(ctx context.Context, input *DeleteObjectInput) (*struct{}, error) {
		input.ID = vocabularyIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, policy.CapVocabularyWrite, policy.ProjectRef{}); err != nil {
			return nil, err
		}
		v, err := store.GetVocabulary(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindVocabulary, v.ID, v.Key); err != nil {
			return nil, err
		}
		if err := store.DeleteVocabulary(ctx, v.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		guard.deleted(ctx, domain.ConfigKindVocabulary, v.ID)
		return nil, nil
	})
}

// vocabularyEvents validates events and gives them IDs.
func vocabularyEvents(vocabularyID string, in []vocabularyEventInput) ([]domain.VocabularyEvent, error) {
	seen := map[string]bool{}
	out := make([]domain.VocabularyEvent, 0, len(in))
	for _, e := range in {
		if e.EventType == "" {
			return nil, fmt.Errorf("%w: vocabulary event without event_type", domain.ErrValidation)
		}
		if seen[e.EventType] {
			return nil, fmt.Errorf("%w: vocabulary event %q is listed twice", domain.ErrValidation, e.EventType)
		}
		seen[e.EventType] = true
		out = append(out, domain.VocabularyEvent{
			ID: NewID("vev"), VocabularyID: vocabularyID, EventType: e.EventType,
			MessageTemplate: e.MessageTemplate, MetadataKeys: e.MetadataKeys,
		})
	}
	return out, nil
}

func vocToResponse(v *domain.Vocabulary) vocabularyResponse {
	events := make([]vocabularyEventResponse, len(v.Events))
	for i, e := range v.Events {
		events[i] = vocabularyEventResponse{
			ID:              e.ID,
			VocabularyID:    e.VocabularyID,
			EventType:       e.EventType,
			MessageTemplate: e.MessageTemplate,
			MetadataKeys:    e.MetadataKeys,
		}
	}
	return vocabularyResponse{
		ID:           v.ID,
		Key:          v.Key,
		Name:         v.Name,
		Description:  v.Description,
		ReleaseEvent: v.ReleaseEvent,
		Events:       events,
		CreatedAt:    v.CreatedAt,
		UpdatedAt:    v.UpdatedAt,
	}
}
