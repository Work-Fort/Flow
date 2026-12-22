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
}

// TeamDirectory lists the teams Hive knows. An error means the list is
// unknown, never a shorter one.
type TeamDirectory interface {
	ListTeams(ctx context.Context) ([]DirectoryTeam, error)
}
