// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// KeyPrefix is the prefix on every Flow-issued scoped API key.
const KeyPrefix = "flk_"

// ScopedKeyRecord is the minimal record returned by a ScopedKeyLookup for a
// key hash match.
type ScopedKeyRecord struct {
	Principal string
	Project   string
	Groups    []string
	ExpiresAt *time.Time
	RevokedAt *time.Time
	// Agent reports that the key was made for the Hive agent Principal.
	Agent bool
}

// ScopedKeyLookup resolves a SHA-256 key hash to an active key or bot identity.
type ScopedKeyLookup interface {
	LookupKeyByHash(ctx context.Context, keyHash string) (*ScopedKeyRecord, error)
}

// GenerateKey generates a new Flow scoped key (`flk_<64-hex>`), a short key ID
// (`flk_<12-hex-of-hash>`), and its SHA-256 hex digest for storage at rest.
func GenerateKey() (plaintext, keyID, keyHash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate scoped key: %w", err)
	}
	plaintext = KeyPrefix + hex.EncodeToString(buf)
	keyID, keyHash = IdentifyKey(plaintext)
	return plaintext, keyID, keyHash, nil
}

// IdentifyKey returns the ID and the stored hash of a plaintext key.
func IdentifyKey(plaintext string) (keyID, keyHash string) {
	keyHash = HashKey(plaintext)
	return KeyPrefix + keyHash[:12], keyHash
}

var generatedKeyRe = regexp.MustCompile(`^` + KeyPrefix + `[0-9a-f]{64}$`)

// IsGeneratedKeyFormat reports whether key has the exact form GenerateKey
// produces.
func IsGeneratedKeyFormat(key string) bool { return generatedKeyRe.MatchString(key) }

// HashKey returns the lowercase SHA-256 hex digest of a raw key.
func HashKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

// IsScopedKey reports whether token uses Flow's scoped-key prefix and has a
// non-empty body.
func IsScopedKey(token string) bool {
	return strings.HasPrefix(token, KeyPrefix) && len(token) > len(KeyPrefix)
}

// ScopedKeyValidator validates Flow scoped keys (`flk_...`) against a
// ScopedKeyLookup implementation.
type ScopedKeyValidator struct {
	lookup ScopedKeyLookup
	now    func() time.Time
	// external are the namespaces of the additional OIDC issuers.
	external []Namespace
}

// NewScopedKeyValidator constructs a ScopedKeyValidator backed by lookup.
func NewScopedKeyValidator(lookup ScopedKeyLookup) *ScopedKeyValidator {
	return &ScopedKeyValidator{
		lookup: lookup,
		now:    func() time.Time { return time.Now().UTC() },
	}
}

// WithExternalNamespaces makes keys whose principal is in one of ns, the
// namespaces of the additional OIDC issuers, authenticate as External. Returns
// v for chaining.
func (v *ScopedKeyValidator) WithExternalNamespaces(ns []Namespace) *ScopedKeyValidator {
	v.external = ns
	return v
}

// Validate hashes token and checks its lifecycle state via lookup.
func (v *ScopedKeyValidator) Validate(ctx context.Context, token string) (Identity, error) {
	if v == nil || v.lookup == nil {
		return Identity{}, fmt.Errorf("%w: scoped key validator unavailable", ErrInvalidToken)
	}
	if !IsScopedKey(token) {
		return Identity{}, fmt.Errorf("%w: invalid scoped key format", ErrInvalidToken)
	}
	rec, err := v.lookup.LookupKeyByHash(ctx, HashKey(token))
	if err != nil || rec == nil {
		return Identity{}, fmt.Errorf("%w: unknown scoped key", ErrInvalidToken)
	}
	if rec.RevokedAt != nil {
		return Identity{}, fmt.Errorf("%w: scoped key revoked", ErrInvalidToken)
	}
	if rec.ExpiresAt != nil && !v.now().Before(*rec.ExpiresAt) {
		return Identity{}, fmt.Errorf("%w: scoped key expired", ErrInvalidToken)
	}
	if strings.TrimSpace(rec.Principal) == "" {
		return Identity{}, errors.New("scoped key missing principal")
	}
	return Identity{
		Subject:    rec.Principal,
		Username:   rec.Principal,
		Name:       rec.Principal,
		Project:    rec.Project,
		Groups:     append([]string(nil), rec.Groups...),
		AuthMethod: "key",
		AgentKey:   rec.Agent,
		External:   slices.ContainsFunc(v.external, func(n Namespace) bool { return n.OwnsName(rec.Principal) }),
	}, nil
}
