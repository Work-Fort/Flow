// SPDX-License-Identifier: Apache-2.0
package domain

import "time"

// APIKey represents a Flow-issued scoped key (flk_*) for an agent, bot, or
// service principal. Plaintext keys are never persisted; only KeyHash
// (SHA-256 hex digest) is stored.
type APIKey struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Principal string     `json:"principal"`
	Project   string     `json:"project,omitempty"`
	Groups    []string   `json:"groups,omitempty"`
	KeyHash   string     `json:"-"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	// Agent reports that the key was made for the Hive agent whose exact ID is
	// Principal. Only such a key acts as that agent in other services.
	Agent bool `json:"agent,omitempty"`
}
