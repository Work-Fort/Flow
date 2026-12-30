// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/localseed"
	"github.com/Work-Fort/Flow/internal/policy"
)

const seedFileDoc = `{
	// About the whole file.
	"channels": {"general": ["*"]}, // another service's
	"groups": {"admin": ["alice"], "ops": ["ops-bot"]},
	"flow": [
		// Why admins may do everything.
		{"id": "r-admin", "project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		// The delegated tier, without an ID.
		{"project": "*", "principals": ["group:ops"], "capabilities": ["policy:operate"]},
	],
	// Unused by Flow.
	"future": {"x": 1},
}
`

// RunPolicyFileSeed tests the one-time import of a policy file on a store.
func RunPolicyFileSeed(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	write := func(t *testing.T, doc string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "permissions.hujson")
		if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	manager := func(t *testing.T, s domain.Store) *policy.Manager {
		t.Helper()
		m, err := policy.NewManager(ctx, s, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	check := func(t *testing.T, s domain.Store, revisions, events int) {
		t.Helper()
		if r, e, _, _ := countSeeded(t, s); r != revisions || e != events {
			t.Fatalf("revisions, events = %d, %d; want %d, %d", r, e, revisions, events)
		}
	}

	t.Run("seed once", func(t *testing.T) {
		s := open(t)
		m, path := manager(t, s), write(t, seedFileDoc)
		if err := m.SeedFromFile(ctx, path); err != nil {
			t.Fatal(err)
		}
		check(t, s, 1, 1)
		rev, err := s.GetLatestPolicyRevision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if rev.Revision != 1 || rev.Source != "policy_file_seed" {
			t.Fatalf("revision %d, source %q", rev.Revision, rev.Source)
		}
		if snap := m.Snapshot(); snap.Source != policy.SourceDatabase || snap.Revision != 1 || snap.SHA256 != rev.SHA256 {
			t.Fatalf("snapshot = %+v", snap)
		}

		// The document is the file, plus the ID of the rule that had none.
		id := m.Current().Flow[1].ID
		if got := strings.Replace(rev.Document, `"id": "`+id+`",`, "", 1); id == "" || strings.Join(strings.Fields(got), "") != strings.Join(strings.Fields(seedFileDoc), "") {
			t.Fatalf("stored document:\n%s", rev.Document)
		}

		events, err := s.ListAuditEventsFiltered(ctx, domain.AuditFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Source   string `json:"source"`
			Revision int64  `json:"revision"`
			SHA256   string `json:"sha256"`
		}
		if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if events[0].Type != domain.AuditEventPolicyImported || payload.Source != rev.Source || payload.Revision != 1 || payload.SHA256 != rev.SHA256 {
			t.Fatalf("audit event %s: %+v", events[0].Type, payload)
		}
		if workers, err := localseed.SeededWorkers(rev); err != nil || workers != nil {
			t.Errorf("SeededWorkers = %v, %v; want none", workers, err)
		}

		// Later starts don't read the file, whatever became of it.
		for _, path := range []string{write(t, `{"flow": []}`), write(t, "not hujson"), filepath.Join(t.TempDir(), "gone")} {
			again := manager(t, s)
			if err := again.SeedFromFile(ctx, path); err != nil {
				t.Fatal(err)
			}
			if got := again.Snapshot(); got.Revision != 1 || got.SHA256 != rev.SHA256 {
				t.Fatalf("restart snapshot = %+v", got)
			}
		}
		check(t, s, 1, 1)
	})

	t.Run("bad file", func(t *testing.T) {
		s := open(t)
		m := manager(t, s)
		for name, path := range map[string]string{
			"missing":            filepath.Join(t.TempDir(), "gone"),
			"unreadable":         t.TempDir(),
			"syntax":             write(t, "{"),
			"unknown capability": write(t, `{"flow": [{"project": "*", "principals": ["a"], "capabilities": ["nope"]}]}`),
			// Accepted from a stored policy, but not from an import.
			"import only check": write(t, `{"flow": [{"project": "*", "principals": ["a*b"], "capabilities": ["project:read"]}]}`),
		} {
			if err := m.SeedFromFile(ctx, path); err == nil {
				t.Errorf("%s: no error", name)
			}
			if m.Current() != nil {
				t.Errorf("%s: a policy is active", name)
			}
		}
		check(t, s, 0, 0)
	})

	t.Run("rollback", func(t *testing.T) {
		s := open(t)
		rev := LocalSeed().Policy
		event := &domain.AuditEvent{ID: "aud_same", Type: domain.AuditEventPolicyImported}
		if err := s.RecordAuditEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateFirstPolicyRevision(ctx, rev, event); err == nil {
			t.Fatal("stored a second audit event with the same ID")
		}
		check(t, s, 0, 1)
	})

	t.Run("after another policy", func(t *testing.T) {
		s := open(t)
		if err := s.ImportLocalSeed(ctx, LocalSeed("k1")); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateFirstPolicyRevision(ctx, LocalSeed().Policy, LocalSeed().Audit); !errors.Is(err, domain.ErrInvalidState) {
			t.Fatalf("second first revision: %v, want ErrInvalidState", err)
		}
		if err := manager(t, s).SeedFromFile(ctx, write(t, seedFileDoc)); err != nil {
			t.Fatal(err)
		}
		check(t, s, 1, 1)
		if rev, err := s.GetLatestPolicyRevision(ctx); err != nil || rev.Source != policy.RevisionSeed {
			t.Fatalf("latest revision = %+v, %v", rev, err)
		}
	})

	t.Run("simultaneous", func(t *testing.T) {
		s := open(t)
		// Both see an empty database before either writes.
		b := &barrierStore{Store: s}
		b.ready.Add(2)
		managers := make([]*policy.Manager, 2)
		for i := range managers {
			m, err := policy.NewManager(ctx, b, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			managers[i] = m
		}
		paths := []string{
			write(t, `{"groups": {"g": ["first"]}, "flow": []}`),
			write(t, `{"groups": {"g": ["second"]}, "flow": []}`),
		}
		errs := make([]error, len(managers))
		var wg sync.WaitGroup
		for i, m := range managers {
			wg.Go(func() { errs[i] = m.SeedFromFile(ctx, paths[i]) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		check(t, s, 1, 1)
		one, two := managers[0].Snapshot(), managers[1].Snapshot()
		if one.Revision != 1 || two.Revision != 1 || one.SHA256 != two.SHA256 {
			t.Fatalf("snapshots differ: %+v, %+v", one, two)
		}
	})
}

// barrierStore lets two first revisions start only together.
type barrierStore struct {
	domain.Store
	ready sync.WaitGroup
}

func (b *barrierStore) CreateFirstPolicyRevision(ctx context.Context, rev *domain.PolicyRevision, event *domain.AuditEvent) error {
	b.ready.Done()
	b.ready.Wait()
	return b.Store.CreateFirstPolicyRevision(ctx, rev, event)
}
