// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

type apiKeyResponse struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Principal string     `json:"principal"`
	Project   string     `json:"project,omitempty"`
	Groups    []string   `json:"groups"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type CreateAPIKeyInput struct {
	Body struct {
		Name      string   `json:"name" doc:"Human-readable key label" minLength:"1"`
		Principal string   `json:"principal" doc:"Principal name bound to the key" minLength:"1"`
		Project   string   `json:"project,omitempty" doc:"Optional project scope (ID or name; stored as the name)"`
		Groups    []string `json:"groups,omitempty" doc:"Optional policy groups"`
		TTLHours  int      `json:"ttl_hours,omitempty" doc:"Optional lifetime in hours (0 = non-expiring)" minimum:"0"`
	}
}

type CreateAPIKeyOutput struct {
	Body struct {
		Key       apiKeyResponse `json:"key"`
		Plaintext string         `json:"plaintext_api_key"`
	}
}

type APIKeyListOutput struct {
	Body []apiKeyResponse
}

func registerKeyRoutes(api huma.API, store domain.APIKeyStore, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID:   "create-api-key",
		Method:        http.MethodPost,
		Path:          "/v1/keys",
		Summary:       "Create a scoped Flow API key (flk_*)",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Keys"},
	}, func(ctx context.Context, input *CreateAPIKeyInput) (*CreateAPIKeyOutput, error) {
		// The key stores the project's name, which "self" rules look up.
		project, err := authz.ProjectFromRequest(ctx, strings.TrimSpace(input.Body.Project))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := requireAuthz(ctx, authz, "bot:manage", project); err != nil {
			return nil, err
		}
		if err := authz.GuardKeyIdentity(ctx, strings.TrimSpace(input.Body.Principal), project, input.Body.Groups); err != nil {
			return nil, mapDomainErr(err)
		}
		plaintext, keyID, keyHash, err := flowauth.GenerateKey()
		if err != nil {
			return nil, huma.NewError(http.StatusInternalServerError, "generate api key: "+err.Error())
		}
		var expiresAt *time.Time
		if input.Body.TTLHours > 0 {
			t := time.Now().UTC().Add(time.Duration(input.Body.TTLHours) * time.Hour)
			expiresAt = &t
		}
		groups := input.Body.Groups
		if groups == nil {
			groups = []string{}
		}
		k := &domain.APIKey{
			ID:        keyID,
			Name:      strings.TrimSpace(input.Body.Name),
			Principal: strings.TrimSpace(input.Body.Principal),
			Project:   project.Name,
			Groups:    groups,
			KeyHash:   keyHash,
			ExpiresAt: expiresAt,
			CreatedAt: time.Now().UTC(),
		}
		k.Agent = authz.keyForAgent(ctx, k.Principal)
		if err := store.CreateAPIKey(ctx, k); err != nil {
			return nil, mapDomainErr(err)
		}
		var out CreateAPIKeyOutput
		out.Body.Key = apiKeyToResponse(k)
		out.Body.Plaintext = plaintext
		return &out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-api-keys",
		Method:      http.MethodGet,
		Path:        "/v1/keys",
		Summary:     "List scoped Flow API keys",
		Tags:        []string{"Keys"},
	}, func(ctx context.Context, _ *struct{}) (*APIKeyListOutput, error) {
		if err := requireAuthz(ctx, authz, "bot:manage", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		keys, err := store.ListAPIKeys(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]apiKeyResponse, 0, len(keys))
		for _, k := range keys {
			resp = append(resp, apiKeyToResponse(k))
		}
		return &APIKeyListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "revoke-api-key",
		Method:        http.MethodDelete,
		Path:          "/v1/keys/{id}",
		Summary:       "Revoke a scoped Flow API key",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Keys"},
	}, func(ctx context.Context, input *IDPathInput) (*struct{}, error) {
		if err := requireAuthz(ctx, authz, "bot:manage", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		if err := store.RevokeAPIKey(ctx, input.ID, time.Now().UTC()); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})
}

func apiKeyToResponse(k *domain.APIKey) apiKeyResponse {
	groups := k.Groups
	if groups == nil {
		groups = []string{}
	}
	return apiKeyResponse{
		ID:        k.ID,
		Name:      k.Name,
		Principal: k.Principal,
		Project:   k.Project,
		Groups:    groups,
		ExpiresAt: k.ExpiresAt,
		RevokedAt: k.RevokedAt,
		CreatedAt: k.CreatedAt,
	}
}
