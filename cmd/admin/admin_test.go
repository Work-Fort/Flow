// SPDX-License-Identifier: GPL-2.0-only
package admin_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/cmd/admin"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

func TestSeedVocabularies_Idempotent(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatalf("sqlite open: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	// First pass — must succeed.
	if err := admin.SeedVocabularies(ctx, store); err != nil {
		t.Fatalf("first seed: %v", err)
	}

	// Second pass — must also succeed (idempotent).
	if err := admin.SeedVocabularies(ctx, store); err != nil {
		t.Fatalf("second seed (idempotent): %v", err)
	}

	vocs, err := store.ListVocabularies(ctx)
	if err != nil {
		t.Fatalf("list vocabularies: %v", err)
	}
	if len(vocs) != 2 {
		t.Errorf("vocabulary count = %d, want 2", len(vocs))
	}

	sdlc, err := store.GetVocabularyByName(ctx, "sdlc")
	if err != nil {
		t.Fatalf("get sdlc: %v", err)
	}
	if sdlc.ReleaseEvent != "task_completed" {
		t.Errorf("sdlc release_event = %q, want task_completed", sdlc.ReleaseEvent)
	}

	bug, err := store.GetVocabularyByName(ctx, "bug-tracker")
	if err != nil {
		t.Fatalf("get bug-tracker: %v", err)
	}
	if bug.ReleaseEvent != "bug_closed" {
		t.Errorf("bug-tracker release_event = %q, want bug_closed", bug.ReleaseEvent)
	}
}

func TestAdminKeyCmd_CreateListRevoke(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "flow.db")

	createCmd := admin.NewCmd()
	createCmd.SetArgs([]string{"key", "create", "--db", dbPath, "--name", "ops", "--principal", "agent-ops", "--project", "flow"})
	if err := createCmd.Execute(); err != nil {
		t.Fatalf("key create: %v", err)
	}

	store, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := store.ListAPIKeys(context.Background())
	store.Close()
	if err != nil || len(keys) != 1 {
		t.Fatalf("ListAPIKeys: %+v err=%v", keys, err)
	}

	listCmd := admin.NewCmd()
	listCmd.SetArgs([]string{"key", "list", "--db", dbPath})
	if err := listCmd.Execute(); err != nil {
		t.Fatalf("key list: %v", err)
	}

	revokeCmd := admin.NewCmd()
	revokeCmd.SetArgs([]string{"key", "revoke", "--db", dbPath, "--id", keys[0].ID})
	if err := revokeCmd.Execute(); err != nil {
		t.Fatalf("key revoke: %v", err)
	}
}
