// SPDX-License-Identifier: GPL-2.0-only
package auth

import (
	"context"
	"strings"
	"testing"
	"time"
)

type fakeKeyLookup struct {
	records map[string]*ScopedKeyRecord
	calls   int
}

func (f *fakeKeyLookup) LookupKeyByHash(_ context.Context, keyHash string) (*ScopedKeyRecord, error) {
	f.calls++
	return f.records[keyHash], nil
}

func TestGenerateKeyAndValidator(t *testing.T) {
	plaintext, keyID, keyHash, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if !strings.HasPrefix(plaintext, KeyPrefix) || len(plaintext) != len(KeyPrefix)+64 {
		t.Fatalf("unexpected plaintext format: %q", plaintext)
	}
	if !strings.HasPrefix(keyID, KeyPrefix) || len(keyID) != len(KeyPrefix)+12 {
		t.Fatalf("unexpected keyID format: %q", keyID)
	}
	if HashKey(plaintext) != keyHash {
		t.Fatalf("HashKey mismatch")
	}

	lookup := &fakeKeyLookup{records: map[string]*ScopedKeyRecord{
		keyHash: {
			Principal: "bot-alpha",
			Project:   "alpha",
			Groups:    []string{"bot"},
		},
	}}
	v := NewScopedKeyValidator(lookup)

	id, err := v.Validate(context.Background(), plaintext)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if id.CanonicalName() != "bot-alpha" || id.Project != "alpha" || id.AuthMethod != "key" {
		t.Fatalf("unexpected identity: %+v", id)
	}

	// Revoked key fails.
	revokedTime := time.Now().UTC()
	lookup.records[keyHash].RevokedAt = &revokedTime
	if _, err := v.Validate(context.Background(), plaintext); err == nil {
		t.Fatal("expected revoked key error")
	}

	// Expired key fails.
	lookup.records[keyHash].RevokedAt = nil
	past := time.Now().UTC().Add(-time.Minute)
	lookup.records[keyHash].ExpiresAt = &past
	if _, err := v.Validate(context.Background(), plaintext); err == nil {
		t.Fatal("expected expired key error")
	}

	// Unknown or non-flk_ token fails without panicking.
	if _, err := v.Validate(context.Background(), "not-a-scoped-key"); err == nil {
		t.Fatal("expected format error for non-flk_ token")
	}
}
