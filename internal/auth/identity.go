// SPDX-License-Identifier: Apache-2.0

// Package auth provides generic OpenID Connect (OIDC) JWT verification,
// dedicated mutual-TLS (mTLS) client certificate authentication, and
// Flow-managed scoped API key validation.
package auth

import (
	"context"
	"errors"
)

var (
	// ErrUnauthorized indicates missing or rejected credentials.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrInvalidToken indicates a malformed or unverified token.
	ErrInvalidToken = errors.New("invalid token")
	// ErrReservedName indicates a valid sign-in whose username or subject
	// belongs to an agent or service, or to another issuer. Its message is
	// shown to the caller.
	ErrReservedName = errors.New("sign-in refused")
)

// RestrictedScopeRefs marks an identity that may only call POST /v1/refs.
const RestrictedScopeRefs = "refs"

// AgentIssuer is the issuer of every agent of this fort's Hive in a
// workfort.common.v1.WorkflowActionContext, whatever credential the agent has.
// It is a value of that contract, never the issuer of a token or of a person.
const AgentIssuer = "urn:workfort:hive:agents"

type contextKey int

const identityContextKey contextKey = iota

// Identity represents an authenticated human, agent, bot, or service caller.
type Identity struct {
	// Issuer is the exact iss claim of the caller's token, or empty for keys and
	// client certificates. Together with Subject it names a person for other
	// services (workfort.common.v1.DelegatedExecutionContext).
	Issuer   string   `json:"issuer,omitempty"`
	Subject  string   `json:"subject"`
	Username string   `json:"username,omitempty"`
	Name     string   `json:"name,omitempty"`
	Project  string   `json:"project,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	// Agent reports that a token of the main issuer marks its caller as an
	// agent or service, which may therefore carry an agent's name.
	Agent      bool   `json:"agent,omitempty"`
	AuthMethod string `json:"auth_method"` // "oidc", "mtls", or "key"
	// AgentKey reports that the caller's API key was made for the Hive agent
	// whose ID is Subject. A key whose name only looks like an agent's has false.
	AgentKey bool `json:"-"`
	// RestrictedScope is empty for full access. A non-empty value confines the
	// caller to the routes of that scope (see RestrictedScopeRefs).
	RestrictedScope string `json:"restricted_scope,omitempty"`
	// External marks a caller signed in by an additional OIDC issuer, such as
	// an outside tester, or by an API key under such a caller's name: never one
	// of the team, whatever the token claims.
	External bool `json:"external,omitempty"`
}

// CanonicalName returns the preferred canonical identifier for the caller
// (Username when set, falling back to Subject).
func (id Identity) CanonicalName() string {
	if id.Username != "" {
		return id.Username
	}
	return id.Subject
}

// ContextWithIdentity returns a copy of ctx with id attached.
func ContextWithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityContextKey, id)
}

// IdentityFromContext retrieves the authenticated Identity from ctx, if present.
func IdentityFromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityContextKey).(Identity)
	return id, ok
}

// Validator validates a bearer credential and returns its Identity.
type Validator interface {
	Validate(ctx context.Context, token string) (Identity, error)
}
