// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

type idValidator flowauth.Identity

func (v idValidator) Validate(context.Context, string) (flowauth.Identity, error) {
	return flowauth.Identity(v), nil
}

type dirFunc func(context.Context) ([]domain.Principal, error)

func (f dirFunc) ListPrincipals(ctx context.Context) ([]domain.Principal, error) { return f(ctx) }

func TestSignInGuard(t *testing.T) {
	names := newReservedNames([]string{"combine"})
	names.setDirectory(dirFunc(func(context.Context) ([]domain.Principal, error) {
		return []domain.Principal{
			{Kind: "user", Principal: "sub-kaz", Username: "kazw"},
			{Kind: "agent", Principal: "agt_1", Username: "flow-dev"},
		}, nil
	}))
	for _, tc := range []struct {
		id      flowauth.Identity
		refused bool
	}{
		{flowauth.Identity{Subject: "sub-kaz", Username: "kazw"}, false},
		{flowauth.Identity{Subject: "s", Username: "nobody-knows"}, false},
		{flowauth.Identity{Subject: "s", Username: "flow-dev"}, true},
		{flowauth.Identity{Subject: "s", Username: "Flow-Dev"}, true},
		{flowauth.Identity{Subject: "s", Username: "agt_1"}, true},
		{flowauth.Identity{Subject: "agt_1", Username: "x"}, true},
		{flowauth.Identity{Subject: "s", Username: "combine"}, true},
		{flowauth.Identity{Subject: "s", Username: "bot_12"}, true},
		{flowauth.Identity{Subject: "s", Username: "system:rule"}, true},
		{flowauth.Identity{Subject: "s", Username: "flow-dev", Agent: true}, false},
	} {
		_, err := (&signInGuard{next: idValidator(tc.id), names: names}).Validate(context.Background(), "")
		if errors.Is(err, flowauth.ErrReservedName) != tc.refused || (err != nil) != tc.refused {
			t.Errorf("%+v: %v, want refused=%v", tc.id, err, tc.refused)
		}
	}
}

// Without Hive people can sign in, and an attempt is not repeated for every
// request; once a list was read, an outage does not lift the check.
func TestSignInGuard_HiveUnavailable(t *testing.T) {
	var calls atomic.Int32
	var up atomic.Bool
	names := newReservedNames(nil)
	names.setDirectory(dirFunc(func(context.Context) ([]domain.Principal, error) {
		calls.Add(1)
		if !up.Load() {
			return nil, domain.ErrRuntimeUnavailable
		}
		return []domain.Principal{{Kind: "agent", Principal: "flow-dev"}}, nil
	}))
	reserved := func() bool { return names.isReserved(context.Background(), "flow-dev") }
	expire := func() {
		names.mu.Lock()
		defer names.mu.Unlock()
		names.triedAt = time.Time{}
		if !names.fetchedAt.IsZero() {
			names.fetchedAt = time.Now().Add(-2 * reservedMaxAge)
		}
	}
	if reserved() || reserved() || calls.Load() != 1 {
		t.Fatalf("unreachable Hive: calls=%d", calls.Load())
	}
	up.Store(true)
	expire()
	if !reserved() {
		t.Fatal("agent name accepted after Hive answered")
	}
	up.Store(false)
	expire()
	if !reserved() || calls.Load() != 3 {
		t.Fatalf("agent name accepted in an outage, calls=%d", calls.Load())
	}
}

func TestSignInGuard_SlowHiveDoesNotBlock(t *testing.T) {
	names := newReservedNames(nil)
	release := make(chan struct{})
	defer close(release)
	names.setDirectory(dirFunc(func(context.Context) ([]domain.Principal, error) {
		<-release
		return nil, nil
	}))
	start := time.Now()
	for range 3 {
		names.isReserved(context.Background(), "kazw")
	}
	if d := time.Since(start); d > 2*reservedWait {
		t.Errorf("three sign-ins took %s", d)
	}
}
