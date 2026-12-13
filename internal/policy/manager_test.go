// SPDX-License-Identifier: Apache-2.0
package policy_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

const managerDoc = `{
	// comment
	"channels": {"general": ["*"]},
	"groups": {"admin": ["alice"], "ops": ["ops-bot"]},
	"flow": [
		{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"project": "*", "principals": ["group:ops"], "capabilities": ["policy:operate"]}
	]
}`

func as(name string) policy.Change {
	return policy.Change{Caller: policy.Caller{Name: name, Username: name}, Source: policy.RevisionAPI}
}

func TestManagerCutoverAndTiers(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(path, []byte(managerDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	dsn := filepath.Join(dir, "flow.db")
	store, err := sqlite.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	file, err := policy.NewReloader(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	m, err := policy.NewManager(ctx, store, file, []string{" kazw ", ""})
	if err != nil {
		t.Fatal(err)
	}
	if s := m.Snapshot(); s.Source != policy.SourceFile || s.Revision != 0 {
		t.Fatalf("snapshot = %s/%d, want file/0", s.Source, s.Revision)
	}

	addAgent := func(p *policy.Policy) error {
		p.Groups["team"] = append(p.Groups["team"], "agent-1")
		return nil
	}
	// Granular writes must not split the file and the database.
	if _, err := m.Mutate(ctx, as("ops-bot"), addAgent); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("mutate in file mode: %v, want ErrInvalidState", err)
	}
	if _, err := m.Replace(ctx, as("ops-bot"), m.Current()); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("operator import: %v, want ErrPermissionDenied", err)
	}
	rev, err := m.Replace(ctx, as("kazw"), m.Current())
	if err != nil {
		t.Fatalf("bootstrap import: %v", err)
	}
	if rev.Revision != 1 || m.Snapshot().Source != policy.SourceDatabase {
		t.Fatalf("after import: revision %d, source %s", rev.Revision, m.Snapshot().Source)
	}
	for _, r := range m.Current().Flow {
		if r.ID == "" {
			t.Fatal("imported rule has no ID")
		}
	}

	stale := int64(0)
	c := as("ops-bot")
	c.Expected = &stale
	if _, err := m.Mutate(ctx, c, addAgent); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("stale expected revision: %v", err)
	}
	if _, err := m.Mutate(ctx, as("agent-1"), addAgent); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("unprivileged mutate: %v", err)
	}
	if _, err := m.Mutate(ctx, as("ops-bot"), addAgent); err != nil {
		t.Fatalf("operator onboard: %v", err)
	}
	if _, err := m.Mutate(ctx, as("ops-bot"), func(p *policy.Policy) error {
		p.Groups["admin"] = append(p.Groups["admin"], "ops-bot")
		return nil
	}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("operator self-promotion: %v", err)
	}
	if _, err := m.Mutate(ctx, as("alice"), func(p *policy.Policy) error {
		p.Flow = append(p.Flow, policy.Rule{Project: "*", Principals: []string{"x"}, Capabilities: []string{"nope"}})
		return nil
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("invalid rule: %v", err)
	}
	if _, err := m.Rollback(ctx, as("ops-bot"), 1); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("operator rollback: %v", err)
	}
	rolled, err := m.Rollback(ctx, as("alice"), 1)
	if err != nil || rolled.Revision != 3 {
		t.Fatalf("rollback: %+v %v", rolled, err)
	}
	if _, ok := m.Current().Groups["team"]; ok {
		t.Fatal("rollback kept the later group")
	}

	// A restart without the file keeps the database policy.
	again, err := policy.NewManager(ctx, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := again.Snapshot(); s.Source != policy.SourceDatabase || s.Revision != 3 || s.SHA256 != rolled.SHA256 {
		t.Fatalf("restart snapshot = %+v", s)
	}

	events, err := store.ListAuditEventsFiltered(ctx, domain.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var types []domain.AuditEventType
	for _, e := range events {
		types = append(types, e.Type)
	}
	want := []domain.AuditEventType{domain.AuditEventPolicyUpdated, domain.AuditEventPolicyUpdated, domain.AuditEventPolicyRolledBack}
	if len(types) != 3 || types[1] != want[1] || types[2] != want[2] {
		t.Fatalf("audit types = %v", types)
	}
}

func TestManagerInactiveWithoutConfiguration(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m, err := policy.NewManager(ctx, store, nil, []string{""})
	if err != nil {
		t.Fatal(err)
	}
	if m.Current() != nil {
		t.Fatal("policy must be inactive without file, revision, or bootstrap admin")
	}
	if _, err := m.Replace(ctx, as("anyone"), &policy.Policy{}); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("replace while inactive: %v, want ErrInvalidState", err)
	}

	boot, err := policy.NewManager(ctx, store, nil, []string{"kazw"})
	if err != nil {
		t.Fatal(err)
	}
	if boot.Current() == nil || boot.Snapshot().Source != policy.SourceEmpty {
		t.Fatal("bootstrap admin must activate an empty, default-deny policy")
	}
}
