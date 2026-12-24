// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// maxRuntimeAgentBody bounds a start request: a wake spec is small.
const maxRuntimeAgentBody = 64 << 10

// Statuses of the runtime agent API (contract with Hive, #workfort-product#213).
const (
	runtimeAgentStarted          = "started"
	runtimeAgentAlreadyRunning   = "already_running"
	runtimeAgentCapacityExceeded = "capacity_exceeded"
	runtimeAgentNotWakeable      = "not_wakeable"
	runtimeAgentStopped          = "stopped"
)

type (
	runtimeAgentInput struct {
		ID      string `path:"id" doc:"Hive agent ID"`
		RawBody []byte `contentType:"application/json"`
	}
	runtimeAgentResponse struct {
		Status            string `json:"status" enum:"started,already_running,capacity_exceeded,not_wakeable,held,stopped"`
		AgentID           string `json:"agent_id"`
		ContainerID       string `json:"container_id,omitempty"`
		RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
		Error             string `json:"error,omitempty"`
		// A pointer, so that false is written and a start leaves it out.
		WasRunning *bool `json:"was_running,omitempty" doc:"Set by stop only: whether the container was running when the stop was requested"`
	}
	runtimeAgentOutput struct {
		Status     int
		RetryAfter string `header:"Retry-After"`
		Body       runtimeAgentResponse
	}
)

// runtimeAgentSpec is what Flow uses of a start request's wake_spec; nil
// without one.
func runtimeAgentSpec(p *flowv1.RuntimeAgentSpec) *domain.AgentWakeSpec {
	if p == nil {
		return nil
	}
	return &domain.AgentWakeSpec{
		StateDrive: p.GetStateDrive(), SecretsDrive: p.GetSecretsDrive(), SecretsDriveReadOnly: p.GetSecretsDriveReadOnly(),
		Shares: p.GetShares(), Cores: int(p.GetCores()), MemoryGiB: int(p.GetMemoryGib()), RunsAs: p.GetRunsAs(),
		Env: p.GetEnv(), RestartPolicy: p.GetRestartPolicy(),
		MaxIdleMinutes: int(p.GetMaxIdleMinutes()), MaxDurationMinutes: int(p.GetMaxDurationMinutes()),
	}
}

// decodeRuntimeAgentBody decodes body into out and checks that its agent_id,
// if set, is the path's.
func decodeRuntimeAgentBody(pathID string, body []byte, out interface {
	proto.Message
	GetAgentId() string
}) error {
	if len(body) > 0 {
		if err := wire.Unmarshal(body, out); err != nil {
			return huma.Error400BadRequest("invalid JSON body: " + err.Error())
		}
	}
	if id := out.GetAgentId(); id != "" && id != pathID {
		return huma.Error400BadRequest("agent_id " + strconv.Quote(id) + " does not match the path's " + strconv.Quote(pathID))
	}
	return nil
}

// runtimeAgentResult turns a wake result into the API's answer.
func runtimeAgentResult(agentID string, res domain.WakeAgentResult) (*runtimeAgentOutput, error) {
	out := &runtimeAgentOutput{Status: http.StatusOK, Body: runtimeAgentResponse{AgentID: agentID, ContainerID: res.NexusVMID}}
	switch res.Status {
	case domain.WakeStatusWaking:
		out.Body.Status = runtimeAgentStarted
	case domain.WakeStatusAlreadyRunning:
		out.Body.Status = runtimeAgentAlreadyRunning
	case domain.WakeStatusCapacityExceeded:
		secs := max(1, int(math.Ceil(res.RetryAfter.Seconds())))
		out.Status, out.RetryAfter = http.StatusTooManyRequests, strconv.Itoa(secs)
		out.Body.Status, out.Body.RetryAfterSeconds, out.Body.Error = runtimeAgentCapacityExceeded, secs, res.Error
	case domain.WakeStatusNotWakeable:
		out.Status = http.StatusUnprocessableEntity
		out.Body.Status, out.Body.Error = runtimeAgentNotWakeable, res.Error
	case domain.WakeStatusHeld:
		out.Status = http.StatusConflict
		out.Body.Status, out.Body.Error = string(domain.WakeStatusHeld), res.Error
	default:
		return nil, huma.Error500InternalServerError("unexpected wake status " + string(res.Status))
	}
	return out, nil
}

func registerRuntimeAgentRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	op := func(id, path, summary, description string) huma.Operation {
		return huma.Operation{
			OperationID: id, Method: http.MethodPost, Path: path, Summary: summary, Tags: []string{"Runtime agents"},
			Description: description + " Needs runtime:agents:write. Only available in local mode; 404 otherwise.",
			// Raw, so that fields Hive adds to the wake spec are ignored.
			SkipValidateBody: true,
			MaxBodyBytes:     maxRuntimeAgentBody,
		}
	}
	// The local-mode check comes first: in cluster mode the API does not exist.
	guard := func(ctx context.Context) error {
		if !svc.RunsAgents() {
			return huma.Error404NotFound("persistent agents are only run in local mode")
		}
		return requireAuthz(ctx, authz, policy.CapRuntimeAgentsWrite, policy.ProjectRef{})
	}
	mapErr := func(err error) error {
		if errors.Is(err, workflow.ErrNoAgentRuntime) {
			return huma.Error404NotFound(err.Error())
		}
		return mapDomainErr(err)
	}

	huma.Register(api, op("start-runtime-agent", "/v1/runtime/agents/{id}/start", "Start a persistent agent's container",
		"Starts the agent's container (labelled dev.workfort.agent=<id>), or creates it from wake_spec when it has none or a stopped one that was created from another image, account, provider or wake_spec, "+
			"with the default agent provider and the network settings, as for workers. Body: {agent_id, wake_spec|null}; "+
			"wake_spec has the fields of Hive's GET /v1/agents/{id}/wake-spec, and holds no secrets. "+
			"Answers 200 started or already_running, 429 capacity_exceeded with retry_after_seconds and Retry-After, "+
			"422 not_wakeable with error (for example without container and wake spec), 409 held while the agent has an open hold, 400 when agent_id is not the path's. "+
			"It never calls Hive's wake."),
		func(ctx context.Context, in *runtimeAgentInput) (*runtimeAgentOutput, error) {
			if err := guard(ctx); err != nil {
				return nil, err
			}
			var b flowv1.StartRuntimeAgentRequest
			if err := decodeRuntimeAgentBody(in.ID, in.RawBody, &b); err != nil {
				return nil, err
			}
			res, err := svc.StartAgent(ctx, in.ID, runtimeAgentSpec(b.GetWakeSpec()))
			if err != nil {
				return nil, mapErr(err)
			}
			return runtimeAgentResult(in.ID, res)
		})

	huma.Register(api, op("stop-runtime-agent", "/v1/runtime/agents/{id}/stop", "Stop a persistent agent's container",
		"Stops the agent's container and keeps it, with its keys and volumes, for the next start. Body: {agent_id}. "+
			"Idempotent: 200 stopped, also when the container is stopped or missing; was_running says whether it was running."),
		func(ctx context.Context, in *runtimeAgentInput) (*runtimeAgentOutput, error) {
			if err := guard(ctx); err != nil {
				return nil, err
			}
			var b flowv1.StopRuntimeAgentRequest
			if err := decodeRuntimeAgentBody(in.ID, in.RawBody, &b); err != nil {
				return nil, err
			}
			wasRunning, err := svc.StopAgent(ctx, in.ID)
			if err != nil {
				return nil, mapErr(err)
			}
			return &runtimeAgentOutput{Status: http.StatusOK, Body: runtimeAgentResponse{Status: runtimeAgentStopped, AgentID: in.ID, WasRunning: &wasRunning}}, nil
		})
}
