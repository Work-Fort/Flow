// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// Levels of a memory review, bottom up.
const (
	MemoryReviewAgent   = "agent"
	MemoryReviewTeam    = "team"
	MemoryReviewProject = "project"
	MemoryReviewOrg     = "org"
)

// PoolReset is an account whose quota window has reset.
type PoolReset struct {
	Provider string
	Account  string
	// ResetAt is when the window reset.
	ResetAt time.Time
}

// DirectoryTeam is a live team with its effective members and the projects
// it owns.
type DirectoryTeam struct {
	ID       string             `json:"id"`
	Slug     string             `json:"slug"`
	Members  []DirectoryMember  `json:"members"`
	Projects []DirectoryProject `json:"projects"`
	// CreatedSeq and HistoryDigest are the team's place in Hive's creation history;
	// zero and empty prove nothing.
	CreatedSeq    uint64 `json:"created_seq,omitempty"`
	HistoryDigest string `json:"creation_history_digest,omitempty"`
}

// DirectoryMember is a member of a DirectoryTeam.
type DirectoryMember struct {
	// Kind is "user" or "agent".
	Kind string `json:"kind"`
	// Principal is the agent ID, or the OIDC sub of a user.
	Principal string `json:"principal"`
	Username  string `json:"username"`
}

// DirectoryProject is a project a team owns.
type DirectoryProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// LeadAgentIDs are the agents that are assigned as Leads of exactly this
	// project. Being one gives no right to merge or publish by itself.
	LeadAgentIDs []string `json:"lead_agent_ids,omitempty"`
}

// TeamDirectory lists the teams Hive knows. An error means the list is
// unknown, never a shorter one. Every call asks Hive, and an answer is as of
// that call: an earlier one is never used when Hive can't be asked.
type TeamDirectory interface {
	ListTeams(ctx context.Context) ([]DirectoryTeam, error)
}

// AgentMemorySource counts the memory documents an agent has. An error means
// the numbers are unknown, never zero: it wraps ErrPermissionDenied when Flow
// may not read them and ErrNotFound when Hive doesn't know the agent or the
// call.
type AgentMemorySource interface {
	// AgentMemory returns how many documents of the agent Flow can read, and
	// how many more there are that it can't.
	AgentMemory(ctx context.Context, agentID string) (readable, unreadable int, err error)
}
