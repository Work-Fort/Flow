// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// maxProviderBody is the largest accepted request body.
const maxProviderBody = 64 << 10

// agentProviderResponse never carries the secret.
type agentProviderResponse struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Model     string    `json:"model"`
	BaseURL   string    `json:"base_url"`
	Auth      string    `json:"auth" doc:"How workers send the key to an anthropic provider; empty for other kinds"`
	IsDefault bool      `json:"is_default"`
	HasSecret bool      `json:"has_secret"`
	UpdatedAt time.Time `json:"updated_at"`
	Status    string    `json:"status" doc:"ready: the provider is set up. It does not mean that the provider accepts the key. key_rejected: the provider rejected the key, and work that uses it waits until secret, base_url, auth or ca_cert changes. More values may be added."`

	StatusChangedAt time.Time `json:"status_changed_at"`
}

func agentProviderToResponse(p *domain.AgentProvider) agentProviderResponse {
	return agentProviderResponse{
		ID: p.ID, Name: p.Name, Kind: string(p.Kind), Model: p.Model, BaseURL: p.BaseURL, Auth: string(p.Auth),
		IsDefault: p.IsDefault, HasSecret: p.Secret != "", UpdatedAt: p.UpdatedAt.UTC(), Status: string(p.Status), StatusChangedAt: p.StatusChangedAt.UTC(),
	}
}

// agentProviderBody is the body of a create or update request.
type agentProviderBody struct {
	Name    *string `json:"name,omitempty" doc:"Unique name; work items and instances refer to it"`
	Kind    *string `json:"kind,omitempty" doc:"anthropic or openai_compatible; cannot be changed"`
	Secret  *string `json:"secret,omitempty" doc:"API key; never returned. Required for anthropic without a custom base_url. Leave it out of an update to keep the stored one"`
	Model   *string `json:"model,omitempty"`
	BaseURL *string `json:"base_url,omitempty" doc:"Required for openai_compatible"`
	Auth    *string `json:"auth,omitempty" doc:"Only for anthropic: api_key (default) sends the key as x-api-key, bearer as Authorization: Bearer"`
	CACert  *string `json:"ca_cert,omitempty" doc:"PEM certificates to trust in addition to the system's"`
}

func (b *agentProviderBody) patch() *domain.AgentProviderPatch {
	return &domain.AgentProviderPatch{
		Name: b.Name, Model: b.Model, BaseURL: b.BaseURL, CACert: b.CACert,
		Auth: (*domain.AgentProviderAuth)(b.Auth), Secret: (*domain.Secret)(b.Secret),
	}
}

// The bodies are raw because Huma's own validation errors quote the body, and
// with it the secret.
type (
	agentProviderCreateInput struct {
		RawBody []byte `contentType:"application/json"`
	}
	agentProviderUpdateInput struct {
		ID      string `path:"id"`
		RawBody []byte `contentType:"application/json"`
	}
	agentProviderDefaultInput struct {
		Body struct {
			ID string `json:"id" doc:"Provider ID"`
		}
	}
	agentProviderOutput     struct{ Body agentProviderResponse }
	agentProviderListOutput struct{ Body []agentProviderResponse }
)

func decodeAgentProvider(raw []byte) (*agentProviderBody, error) {
	return decodeSecretBody[agentProviderBody](raw, "the body must be a JSON object with no fields other than name, kind, secret, model, base_url, auth and ca_cert, all strings")
}

// decodeSecretBody decodes a JSON object. Its only error is message, which must
// not depend on the body.
func decodeSecretBody[T any](raw []byte, message string) (*T, error) {
	var b *T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(&b)
	if err == nil {
		if _, end := dec.Token(); !errors.Is(end, io.EOF) {
			err = errors.New("trailing data")
		}
	}
	if err != nil || b == nil {
		return nil, huma.Error422UnprocessableEntity(message)
	}
	return b, nil
}

func mapAgentProviderErr(err error) error {
	if errors.Is(err, domain.ErrValidation) {
		return huma.Error422UnprocessableEntity(err.Error())
	}
	return mapDomainErr(err)
}

func registerAgentProviderRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	const (
		root = "/v1/agent-providers"
		one  = root + "/{id}"
	)
	op := func(id, method, path, summary string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"Agent providers"},
			Description: "Only available in local mode; 409 otherwise."}
	}
	withBody := func(o huma.Operation) huma.Operation {
		o.SkipValidateBody = true
		o.MaxBodyBytes = maxProviderBody + 1 // Huma refuses a body of exactly the limit
		return o
	}
	require := func(ctx context.Context, capability string) error { return requireAuthz(ctx, authz, capability, "") }
	respond := func(p *domain.AgentProvider, err error) (*agentProviderOutput, error) {
		if err != nil {
			return nil, mapAgentProviderErr(err)
		}
		return &agentProviderOutput{Body: agentProviderToResponse(p)}, nil
	}

	huma.Register(api, op("list-agent-providers", http.MethodGet, root, "List agent providers"),
		func(ctx context.Context, _ *struct{}) (*agentProviderListOutput, error) {
			if err := require(ctx, policy.CapProviderRead); err != nil {
				return nil, err
			}
			list, err := svc.ListAgentProviders(ctx)
			if err != nil {
				return nil, mapAgentProviderErr(err)
			}
			out := make([]agentProviderResponse, len(list))
			for i, p := range list {
				out[i] = agentProviderToResponse(p)
			}
			return &agentProviderListOutput{Body: out}, nil
		})

	huma.Register(api, op("get-agent-provider", http.MethodGet, one, "Get an agent provider"),
		func(ctx context.Context, in *IDPathInput) (*agentProviderOutput, error) {
			if err := require(ctx, policy.CapProviderRead); err != nil {
				return nil, err
			}
			return respond(svc.GetAgentProvider(ctx, in.ID))
		})

	create := withBody(op("create-agent-provider", http.MethodPost, root, "Add an agent provider; the first one becomes the default"))
	create.DefaultStatus = http.StatusCreated
	huma.Register(api, create, func(ctx context.Context, in *agentProviderCreateInput) (*agentProviderOutput, error) {
		if err := require(ctx, policy.CapProviderManage); err != nil {
			return nil, err
		}
		b, err := decodeAgentProvider(in.RawBody)
		if err != nil {
			return nil, err
		}
		kind := ""
		if b.Kind != nil {
			kind = *b.Kind
		}
		return respond(svc.AddAgentProvider(ctx, domain.AgentProviderKind(kind), b.patch(), resolveActorFromContext(ctx, "")))
	})

	huma.Register(api, withBody(op("update-agent-provider", http.MethodPatch, one, "Change an agent provider; the next worker uses the new settings")),
		func(ctx context.Context, in *agentProviderUpdateInput) (*agentProviderOutput, error) {
			if err := require(ctx, policy.CapProviderManage); err != nil {
				return nil, err
			}
			b, err := decodeAgentProvider(in.RawBody)
			if err != nil {
				return nil, err
			}
			if b.Kind != nil {
				return nil, huma.Error422UnprocessableEntity("kind cannot be changed; add another provider instead")
			}
			return respond(svc.UpdateAgentProvider(ctx, in.ID, b.patch(), resolveActorFromContext(ctx, "")))
		})

	remove := op("delete-agent-provider", http.MethodDelete, one, "Remove an agent provider and its secret")
	remove.DefaultStatus = http.StatusNoContent
	huma.Register(api, remove, func(ctx context.Context, in *IDPathInput) (*struct{}, error) {
		if err := require(ctx, policy.CapProviderManage); err != nil {
			return nil, err
		}
		return nil, mapAgentProviderErr(svc.RemoveAgentProvider(ctx, in.ID, resolveActorFromContext(ctx, "")))
	})

	huma.Register(api, op("set-default-agent-provider", http.MethodPut, root+"/default", "Set the default agent provider"),
		func(ctx context.Context, in *agentProviderDefaultInput) (*agentProviderOutput, error) {
			if err := require(ctx, policy.CapProviderManage); err != nil {
				return nil, err
			}
			return respond(svc.SetDefaultAgentProvider(ctx, in.Body.ID, resolveActorFromContext(ctx, "")))
		})

	// Document the raw bodies.
	schema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[agentProviderBody](), true, "AgentProviderBody")
	for _, o := range []*huma.Operation{api.OpenAPI().Paths[root].Post, api.OpenAPI().Paths[one].Patch} {
		o.RequestBody.Content["application/json"].Schema = schema
	}
}
