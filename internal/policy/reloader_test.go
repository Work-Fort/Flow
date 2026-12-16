// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReloader_HotReloadAndInvalidPreservation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(path, []byte(`{"flow": [{"project": "*", "principals": ["alice"], "capabilities": ["project:read"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rel, err := NewReloader(ctx, path, 25*time.Millisecond)
	if err != nil {
		t.Fatalf("NewReloader: %v", err)
	}
	defer rel.Close()

	if !rel.Current().Can("alice", "alice", nil, "project:read", ProjectRef{Name: "flow"}, ProjectRef{}) {
		t.Fatal("initial policy should allow alice")
	}

	// Write invalid policy; reload must fail while preserving previous policy.
	tmpBad := filepath.Join(dir, ".tmp-bad")
	if err := os.WriteFile(tmpBad, []byte(`{"flow": [{"project": "*", "principals": ["alice"], "capabilities": ["invalid:cap"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpBad, path); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if !rel.Current().Can("alice", "alice", nil, "project:read", ProjectRef{Name: "flow"}, ProjectRef{}) {
		t.Fatal("previous valid policy should still be active after invalid reload")
	}

	// Atomic rename of new valid policy grants bob.
	tmpGood := filepath.Join(dir, ".tmp-good")
	if err := os.WriteFile(tmpGood, []byte(`{"flow": [{"project": "*", "principals": ["bob"], "capabilities": ["project:read"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpGood, path); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rel.Current().Can("bob", "bob", nil, "project:read", ProjectRef{Name: "flow"}, ProjectRef{}) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("policy reload did not swap in bob rule within 2s")
}
