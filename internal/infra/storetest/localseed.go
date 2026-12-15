// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// LocalSeed returns a small valid seed with one key per ID.
func LocalSeed(keyIDs ...string) *domain.LocalSeed {
	s := &domain.LocalSeed{
		Policy: &domain.PolicyRevision{
			GroupsJSON: json.RawMessage(`{}`), RulesJSON: json.RawMessage(`[]`), Source: "seed", Actor: "local-seed", SHA256: "x",
		},
		Audit: &domain.AuditEvent{Type: domain.AuditEventPolicyImported, AgentName: "local-seed"},
		Settings: domain.LocalSettings{
			OIDCIssuer: "http://127.0.0.1:1", OIDCJWKSURL: "http://pylon/jwks", OIDCAudience: "aud", OIDCClientID: "cid",
			Peers: map[string]domain.LocalPeer{"hive": {BaseURL: "http://hive:1", AdminKey: "hvk_secret", WorkerScopes: []string{"a", "b"}}},
		},
	}
	for _, id := range keyIDs {
		s.Keys = append(s.Keys, &domain.APIKey{ID: id, Name: "flow", Principal: "flow", KeyHash: "hash-" + id})
	}
	return s
}

// countSeeded returns how many of each seeded thing the store holds.
func countSeeded(t *testing.T, s domain.Store) (revisions, events, keys, settings int) {
	t.Helper()
	ctx := context.Background()
	revs, err := s.ListPolicyRevisions(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := s.ListAuditEventsFiltered(ctx, domain.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	ks, err := s.ListAPIKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	switch _, err := s.GetLocalSettings(ctx); {
	case err == nil:
		settings = 1
	case !errors.Is(err, domain.ErrNotFound):
		t.Fatal(err)
	}
	return len(revs), len(evs), len(ks), settings
}

// RunLocalSeed runs the LocalSeedStore contract tests.
func RunLocalSeed(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	check := func(t *testing.T, s domain.Store, rev, ev, keys, settings int) {
		t.Helper()
		a, b, c, d := countSeeded(t, s)
		if a != rev || b != ev || c != keys || d != settings {
			t.Fatalf("revisions, events, keys, settings = %d, %d, %d, %d; want %d, %d, %d, %d", a, b, c, d, rev, ev, keys, settings)
		}
	}

	t.Run("import once", func(t *testing.T) {
		s := open(t)
		seed := LocalSeed("k1", "k2")
		if err := s.ImportLocalSeed(ctx, seed); err != nil {
			t.Fatal(err)
		}
		check(t, s, 1, 1, 2, 1)
		rev, err := s.GetLatestPolicyRevision(ctx)
		if err != nil || rev.Revision != 1 || rev.Source != "seed" {
			t.Fatalf("revision = %+v, %v", rev, err)
		}
		got, err := s.GetLocalSettings(ctx)
		if err != nil || !reflect.DeepEqual(*got, seed.Settings) {
			t.Fatalf("settings differ after the round trip (err %v)", err)
		}
		if err := s.ImportLocalSeed(ctx, LocalSeed("k3")); !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("second import: %v, want ErrInvalidState", err)
		}
		check(t, s, 1, 1, 2, 1)
	})

	t.Run("refused after another policy", func(t *testing.T) {
		s := open(t)
		if _, err := s.AppendPolicyRevision(ctx, 0, LocalSeed().Policy); err != nil {
			t.Fatal(err)
		}
		if err := s.ImportLocalSeed(ctx, LocalSeed("k1")); !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("import: %v, want ErrInvalidState", err)
		}
		check(t, s, 1, 0, 0, 0)
	})

	t.Run("rollback", func(t *testing.T) {
		s := open(t)
		if err := s.ImportLocalSeed(ctx, LocalSeed("same", "same")); !errors.Is(err, domain.ErrAlreadyExists) {
			t.Fatalf("import: %v, want ErrAlreadyExists", err)
		}
		check(t, s, 0, 0, 0, 0)
		if err := s.ImportLocalSeed(ctx, LocalSeed("k1")); err != nil {
			t.Fatalf("retry: %v", err)
		}
		check(t, s, 1, 1, 1, 1)
	})

	t.Run("simultaneous", func(t *testing.T) {
		s := open(t)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, id := range []string{"k1", "k2"} {
			wg.Go(func() { errs[i] = s.ImportLocalSeed(ctx, LocalSeed(id)) })
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), domain.ErrInvalidState) {
			t.Fatalf("errors = %v; want one success and one ErrInvalidState", errs)
		}
		check(t, s, 1, 1, 1, 1)
	})
}
