// SPDX-License-Identifier: Apache-2.0
package domain

import "context"

// Principal is a person or agent of the Hive principal directory.
type Principal struct {
	// Kind is "user" or "agent".
	Kind string `json:"kind"`
	// Principal is the canonical ID: the OIDC sub of a user, the agent ID of
	// an agent. Work items store it as assigned_agent_id.
	Principal   string   `json:"principal"`
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name"`
	Teams       []string `json:"teams"`
	TeamID      string   `json:"team_id"`
	IsLead      bool     `json:"is_lead"`
	Enabled     bool     `json:"enabled"`
}

// PrincipalDirectory lists the principals Hive knows.
type PrincipalDirectory interface {
	// ListPrincipals returns every principal. It wraps ErrNotFound when the
	// directory does not exist (an older Hive) and ErrRuntimeUnavailable
	// when Hive cannot be reached.
	ListPrincipals(ctx context.Context) ([]Principal, error)
}

// FreshPrincipalDirectory is a directory that can also be read as it is now.
type FreshPrincipalDirectory interface {
	// FreshPrincipals asks Hive every time and never falls back to an older
	// copy: without an answer it fails. Unlike ListPrincipals it also returns
	// the entries without a canonical ID.
	FreshPrincipals(ctx context.Context) ([]Principal, error)
}
