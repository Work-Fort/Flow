// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
)

// AgentWakeSpec is the part of a persistent agent's Hive wake spec (Hive
// GET /v1/agents/{id}/wake-spec) that the local runtime uses. Hive's other
// fields (node_url, node_id, vm_name, network_id, tags, root_size,
// stopped_ttl_sec, ...) belong to Nexus and are ignored, as are fields Hive
// adds later. Hive checks only the format of a wake spec, and whoever writes it
// may be another agent, so all of it is untrusted input. Env holds no secrets: credentials come from Flow's agent
// providers, as for workers.
type AgentWakeSpec struct {
	StateDrive           string            `json:"state_drive,omitempty"`
	SecretsDrive         string            `json:"secrets_drive,omitempty"`
	SecretsDriveReadOnly bool              `json:"secrets_drive_read_only,omitempty"`
	Shares               []string          `json:"shares,omitempty"`
	Cores                int               `json:"cores,omitempty"`
	MemoryGiB            int               `json:"memory_gib,omitempty"`
	RunsAs               string            `json:"runs_as,omitempty"`
	Env                  map[string]string `json:"env,omitempty"`
	RestartPolicy        string            `json:"restart_policy,omitempty"`
	MaxIdleMinutes       int               `json:"max_idle_minutes,omitempty"`
	MaxDurationMinutes   int               `json:"max_duration_minutes,omitempty"`
}

// AgentContainerSpec is everything the local runtime needs to create a
// persistent agent's container. Flow builds it from the agent's wake spec and
// its own agent provider and network settings.
type AgentContainerSpec struct {
	// AgentID is also the identity whose service keys the agent gets.
	AgentID string
	Image   string
	Env     map[string]string
	// Secrets are files only the agent can read.
	Secrets []WorkerSecret
	// SignIn mounts a sign-in provider's volume; nil otherwise.
	SignIn *WorkerSignIn
	// Account is the Hive account the agent runs on; nil otherwise.
	Account *WorkerAccount
	// HostGateway makes the host reachable as host.docker.internal.
	HostGateway bool
	NetworkID   string
	// NetworkSettings are the company network settings among Secrets, without
	// user names and passwords. A container with others is outdated.
	NetworkSettings string
	// AgentProvider, AgentProviderID and AgentProviderGeneration say which
	// provider the agent uses, if any.
	AgentProvider           string
	AgentProviderID         string
	AgentProviderGeneration int64
	// StateVolume and SecretsVolume are named volumes that persist across
	// restarts; SecretsVolume may be empty. An existing volume is only used if
	// it was created for this agent.
	StateVolume     string
	SecretsVolume   string
	SecretsReadOnly bool
	// Shares are named volumes shared with other persistent agents. An existing
	// volume is only used if it was created as a share.
	Shares []string
	// RestartPolicy is the engine's: no, always, unless-stopped or on-failure.
	RestartPolicy string
	WorkerSizing
}

// AgentContainerState says whether a persistent agent has a container.
type AgentContainerState string

// The states of a persistent agent's container.
const (
	AgentContainerNone    AgentContainerState = "none"
	AgentContainerStopped AgentContainerState = "stopped"
	AgentContainerRunning AgentContainerState = "running"
)

// AgentRuntime runs persistent agents as long-lived containers (local mode).
// Its WakeAgent starts an agent's existing container and answers
// WakeStatusNotWakeable when there is none.
type AgentRuntime interface {
	AgentWaker
	// AgentContainerState looks for the agent's container.
	AgentContainerState(ctx context.Context, agentID string) (AgentContainerState, error)
	// CreateAgent creates and starts the container of spec.AgentID. If the
	// agent already has one, that one is started instead, except that a stopped
	// one that was not created from spec, or from another image of the same
	// name, is replaced. A running one is never touched.
	CreateAgent(ctx context.Context, spec AgentContainerSpec) (WakeAgentResult, error)
	// StopAgent stops the agent's container and keeps it. An agent without a
	// container, or with a stopped one, is not an error.
	// wasRunning says whether it was running when the stop was requested.
	StopAgent(ctx context.Context, agentID string) (wasRunning bool, err error)
}

// AgentWakeSpecSource reads an agent's wake spec; nil without an error when
// the agent has none.
type AgentWakeSpecSource interface {
	GetAgentWakeSpec(ctx context.Context, agentID string) (*AgentWakeSpec, error)
}

// AgentVMSource tells whether an agent has a persistent VM. An unknown agent
// has none; an error means that it could not be told.
type AgentVMSource interface {
	HasAgentVM(ctx context.Context, agentID string) (bool, error)
}
