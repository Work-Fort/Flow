// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// maxNetworkBody leaves room for escaped line breaks in the certificates.
const maxNetworkBody = 2 * (domain.MaxNetworkCABundle + domain.MaxNetworkNoProxy + 2*domain.MaxNetworkProxy)

// agentNetworkBody is the body of requests and responses. The fields are those
// of Combine's /api/v1/network; keep the two alike.
type agentNetworkBody struct {
	HTTPProxy          string `json:"http_proxy,omitempty" doc:"http:// or https:// URL; may contain a URL-encoded user name and password, which are never returned"`
	HTTPProxyHasCreds  bool   `json:"http_proxy_has_credentials,omitempty" doc:"Only in responses; ignored in requests"`
	HTTPSProxy         string `json:"https_proxy,omitempty" doc:"Like http_proxy, for https addresses"`
	HTTPSProxyHasCreds bool   `json:"https_proxy_has_credentials,omitempty" doc:"Only in responses; ignored in requests"`
	NoProxy            string `json:"no_proxy,omitempty" doc:"Comma-separated hosts to reach without the proxy. Flow adds this machine and the WorkFort services when it uses the list"`
	CABundle           string `json:"ca_bundle,omitempty" doc:"PEM certificates to trust in addition to the normal ones"`
}

// agentNetworkResponse always has all fields.
type agentNetworkResponse struct {
	HTTPProxy          string `json:"http_proxy" doc:"Without user name and password"`
	HTTPProxyHasCreds  bool   `json:"http_proxy_has_credentials"`
	HTTPSProxy         string `json:"https_proxy" doc:"Without user name and password"`
	HTTPSProxyHasCreds bool   `json:"https_proxy_has_credentials"`
	NoProxy            string `json:"no_proxy"`
	CABundle           string `json:"ca_bundle"`
}

type (
	// Raw for the same reason as the agent provider bodies.
	agentNetworkInput struct {
		RawBody []byte `contentType:"application/json"`
	}
	agentNetworkOutput struct{ Body agentNetworkResponse }
)

func registerAgentNetworkRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	const path = "/v1/agent-network"
	op := func(id, method, summary, description string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"Agent network"},
			Description: description + " Only available in local mode; 409 otherwise."}
	}
	respond := func(n domain.AgentNetwork, err error) (*agentNetworkOutput, error) {
		if err != nil {
			return nil, mapAgentProviderErr(err)
		}
		out := agentNetworkResponse{NoProxy: n.NoProxy, CABundle: n.CABundle}
		out.HTTPProxy, out.HTTPProxyHasCreds = domain.RedactProxy(n.HTTPProxy)
		out.HTTPSProxy, out.HTTPSProxyHasCreds = domain.RedactProxy(n.HTTPSProxy)
		return &agentNetworkOutput{Body: out}, nil
	}

	huma.Register(api, op("get-agent-network", http.MethodGet, "Get the proxy and extra certificates",
		"Proxy user names and passwords are left out, so do not send the result back with PUT."),
		func(ctx context.Context, _ *struct{}) (*agentNetworkOutput, error) {
			if err := requireAuthz(ctx, authz, policy.CapProviderRead, policy.ProjectRef{}); err != nil {
				return nil, err
			}
			return respond(svc.GetAgentNetwork(ctx))
		})

	put := op("set-agent-network", http.MethodPut, "Replace the proxy and extra certificates",
		"An empty or missing field clears that setting. Workers started from then on and Flow's next GitHub request use the new settings.")
	put.SkipValidateBody = true
	put.MaxBodyBytes = maxNetworkBody + 1 // Huma refuses a body of exactly the limit
	huma.Register(api, put, func(ctx context.Context, in *agentNetworkInput) (*agentNetworkOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapProviderManage, policy.ProjectRef{}); err != nil {
			return nil, err
		}
		b, err := decodeSecretBody[agentNetworkBody](in.RawBody, "the body must be a JSON object with no fields other than the strings http_proxy, https_proxy, no_proxy and ca_bundle")
		if err != nil {
			return nil, err
		}
		return respond(svc.SetAgentNetwork(ctx, domain.AgentNetwork{
			HTTPProxy: domain.Secret(b.HTTPProxy), HTTPSProxy: domain.Secret(b.HTTPSProxy), NoProxy: b.NoProxy, CABundle: b.CABundle,
		}, resolveActorFromContext(ctx, "")))
	})

	api.OpenAPI().Paths[path].Put.RequestBody.Content["application/json"].Schema =
		api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[agentNetworkBody](), true, "AgentNetworkBody")
}
