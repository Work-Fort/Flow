// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Namespace holds the prefixes that keep the people of an additional OIDC
// issuer apart from the main issuer's: whatever such a token claims, its subject
// and groups cannot name an internal user, agent or group.
type Namespace struct {
	SubjectPrefix string
	// UsernamePrefix may be empty. Usernames then look like internal ones, so
	// they never count as a name in the policy.
	UsernamePrefix string
	GroupsPrefix   string
}

func (n Namespace) validate() error {
	for _, p := range []struct{ name, value string }{
		{"subject", n.SubjectPrefix}, {"username", n.UsernamePrefix}, {"groups", n.GroupsPrefix},
	} {
		if p.value == "" && p.name == "username" {
			continue
		}
		if p.value == "" || strings.ContainsAny(p.value, "* \t\r\n") {
			return fmt.Errorf("the %s prefix %q must be non-empty, without spaces or \"*\"", p.name, p.value)
		}
	}
	return nil
}

// apply moves id into the namespace. It never marks the caller as an agent.
func (n Namespace) apply(id Identity) Identity {
	id.Subject = n.SubjectPrefix + id.Subject
	id.Username = n.UsernamePrefix + id.Username
	groups := make([]string, 0, len(id.Groups))
	for _, g := range id.Groups {
		groups = append(groups, n.GroupsPrefix+g)
	}
	id.Groups = groups
	id.External, id.Agent = true, false
	return id
}

// OwnsName reports whether name is a subject or username of the namespace,
// ignoring case. Without a username prefix it cannot tell usernames.
func (n Namespace) OwnsName(name string) bool {
	return hasPrefixFold(name, n.SubjectPrefix) || hasPrefixFold(name, n.UsernamePrefix)
}

// OwnsUsername reports whether username is one that the prefix marks as the
// namespace's own, ignoring case, for a caller with subject. An empty subject is
// unknown and fits every namespace.
func (n Namespace) OwnsUsername(subject, username string) bool {
	return hasPrefixFold(username, n.UsernamePrefix) && (subject == "" || hasPrefixFold(subject, n.SubjectPrefix))
}

// MayOwnPrefix reports whether a subject or username of the namespace can start
// with prefix, ignoring case.
func (n Namespace) MayOwnPrefix(prefix string) bool {
	return n.OwnsName(prefix) || hasPrefixFold(n.SubjectPrefix, prefix) || hasPrefixFold(n.UsernamePrefix, prefix)
}

// OwnsGroup reports whether group is a group of the namespace, ignoring case.
func (n Namespace) OwnsGroup(group string) bool { return hasPrefixFold(group, n.GroupsPrefix) }

func hasPrefixFold(s, prefix string) bool {
	s = strings.TrimSpace(s)
	return prefix != "" && len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// overlaps reports whether a name could belong to both namespaces. An empty
// username prefix overlaps with nothing: those usernames are not told apart by it.
func (n Namespace) overlaps(o Namespace) bool {
	either := func(a, b string) bool { return hasPrefixFold(a, b) || hasPrefixFold(b, a) }
	return either(n.SubjectPrefix, o.SubjectPrefix) || either(n.UsernamePrefix, o.UsernamePrefix) ||
		either(n.GroupsPrefix, o.GroupsPrefix)
}

// MultiIssuer validates JWTs of several issuers. A token goes to the provider
// whose issuer equals its iss claim exactly; any other token is rejected.
type MultiIssuer struct {
	providers map[string]*OIDCProvider
}

// NewMultiIssuer returns a validator over providers. At most one of them, the
// main issuer, may lack a Namespace, and namespaces may not overlap.
func NewMultiIssuer(providers ...*OIDCProvider) (*MultiIssuer, error) {
	m := &MultiIssuer{providers: make(map[string]*OIDCProvider, len(providers))}
	for i, p := range providers {
		if _, dup := m.providers[p.cfg.Issuer]; dup {
			return nil, fmt.Errorf("oidc issuer %s is configured twice", p.cfg.Issuer)
		}
		for _, o := range providers[:i] {
			switch a, b := p.cfg.Namespace, o.cfg.Namespace; {
			case a == nil && b == nil:
				return nil, errors.New("only one oidc issuer may have no name prefixes")
			case a != nil && b != nil && a.overlaps(*b):
				return nil, fmt.Errorf("oidc issuers %s and %s need different name prefixes, none starting with another", o.cfg.Issuer, p.cfg.Issuer)
			}
		}
		m.providers[p.cfg.Issuer] = p
	}
	return m, nil
}

// Validate implements Validator.
func (m *MultiIssuer) Validate(ctx context.Context, rawJWT string) (Identity, error) {
	iss, err := unverifiedIssuer(rawJWT)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	p := m.providers[iss]
	if p == nil {
		return Identity{}, fmt.Errorf("%w: issuer %q is not trusted", ErrInvalidToken, iss)
	}
	return p.Validate(ctx, rawJWT)
}

// unverifiedIssuer reads the iss claim only to choose the provider, which then
// verifies the signature and the claim.
func unverifiedIssuer(rawJWT string) (string, error) {
	parts := strings.Split(rawJWT, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed jwt")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("malformed jwt payload: %w", err)
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", fmt.Errorf("malformed jwt claims: %w", err)
	}
	return claims.Issuer, nil
}
