// SPDX-License-Identifier: Apache-2.0
package policy_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/log"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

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
	// A delegated admin may not replace the file, even with the same policy.
	draft := &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Hujson{Hujson: managerDoc}}
	if _, _, err := m.SaveDraft(ctx, as("ops-bot"), draft); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("delegated save over the file: %v", err)
	}
	if r, err := m.CheckDraft(ctx, as("ops-bot").Caller, draft); err != nil || r.GetValid() {
		t.Fatalf("delegated check over the file = %v, %v", r, err)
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
	// Nor with the shared API, although this only takes back their own change.
	if _, _, err := m.RestoreRevision(ctx, as("ops-bot"), 1); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("operator restore: %v", err)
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

func TestManagerWarnsAboutUnknownProjectIDs(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	logged := func(when string, want bool) {
		t.Helper()
		if got := strings.Contains(logs.String(), "prj_gone"); got != want {
			t.Errorf("%s: warning logged = %v, want %v: %s", when, got, want, logs.String())
		}
		if strings.Contains(logs.String(), "prj_here") {
			t.Errorf("%s: warned about an existing project: %s", when, logs.String())
		}
		logs.Reset()
	}

	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.Open(filepath.Join(dir, "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_x", Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateProject(ctx, &domain.Project{ID: "prj_here", Name: "here", ChannelName: "#here", VocabularyID: "voc_x"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "permissions.hujson")
	doc := `{"flow": [
		{"project": "prj_here", "principals": ["a"], "capabilities": ["project:read"]},
		{"project": "prj_gone", "principals": ["a"], "capabilities": ["project:read"]},
		{"project": "no-such-name", "principals": ["a"], "capabilities": ["project:read"]}
	]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := policy.NewReloader(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	m, err := policy.NewManager(ctx, store, file, nil)
	if err != nil {
		t.Fatal(err)
	}
	logged("start with a file", true)

	offline := policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}
	if _, err := m.Replace(ctx, offline, file.Current()); err != nil {
		t.Fatal(err)
	}
	logged("import", true)
	if w, err := m.UnknownProjects(ctx, m.Current()); err != nil || len(w) != 1 {
		t.Errorf("UnknownProjects = %v, %v; want one", w, err)
	}
	if _, err := policy.NewManager(ctx, store, nil, nil); err != nil {
		t.Fatal(err)
	}
	logged("start with a database policy", true)
	if err := m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	logged("refresh without a new revision", false)
}
