// SPDX-License-Identifier: Apache-2.0

//go:build !e2e

package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/policy"
)

func writePolicyFile(t *testing.T, doc string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRunRefusesBadPolicyFile covers the whole startup path up to the listeners.
func TestRunRefusesBadPolicyFile(t *testing.T) {
	for name, path := range map[string]string{
		"missing":    filepath.Join(t.TempDir(), "absent.hujson"),
		"unreadable": t.TempDir(),
		"invalid":    writePolicyFile(t, `{"flow": [{"project": "*", "principals": ["a"], "capabilities": ["nope"]}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "flow.db")
			// Not even a bootstrap admin makes up for the file.
			setup(t, map[string]string{
				"FLOW_WORKER_RUNTIME": "", "FLOW_POLICY_FILE": path, "FLOW_BOOTSTRAP_ADMIN": "root", "FLOW_DB": db,
				"FLOW_BOT_KEYS_DIR": t.TempDir(), "FLOW_PORT": "0",
			})
			if err := run(); err == nil || !strings.Contains(err.Error(), "--policy-file "+path) {
				t.Fatalf("run() = %v, want an error about the policy file", err)
			}
			if n := revisions(t, openStore(t, db)); n != 0 {
				t.Errorf("%d policy revisions were written", n)
			}
		})
	}
}

func TestLocalSeedWinsOverPolicyFile(t *testing.T) {
	store := openStore(t, "")
	setup(t, map[string]string{"FLOW_WORKER_RUNTIME": "local", "FLOW_SEED_FILE": writeSeed(t, seedDoc("http://peer"))})
	if err := importLocalSeed(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	m, err := loadPolicy(t.Context(), store, filepath.Join(t.TempDir(), "absent.hujson"), nil)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := store.GetLatestPolicyRevision(t.Context())
	if err != nil || rev.Revision != 1 || rev.Source != policy.RevisionSeed || m.Snapshot().Revision != 1 {
		t.Fatalf("latest revision = %+v, %v", rev, err)
	}
	if !strings.Contains(logs.String(), "--policy-file is ignored and can be removed") {
		t.Errorf("logs = %s", logs)
	}
	if strings.Contains(logs.String(), "bootstrap admins are active") {
		t.Error("logged bootstrap admins, but there are none")
	}
}

func TestLoadPolicyKeepsBootstrapAdmins(t *testing.T) {
	store := openStore(t, "")
	path := writePolicyFile(t, `{"groups": {"admin": ["alice"]}, "flow": [{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]}]}`)
	for _, start := range []string{"seed", "restart"} {
		logs := captureLogs(t)
		m, err := loadPolicy(t.Context(), store, path, []string{"root", ""})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs.String(), "bootstrap admins are active") || !strings.Contains(logs.String(), "root") {
			t.Errorf("%s: logs = %s", start, logs)
		}
		if doc, err := m.Current().Source(); err != nil || strings.Contains(doc, "root") {
			t.Errorf("%s: the bootstrap admin was written to the policy: %s, %v", start, doc, err)
		}
		external := policy.Change{Caller: policy.Caller{Name: "root", Username: "root", External: true}, Source: policy.RevisionAPI}
		if _, err := m.Replace(t.Context(), external, m.Current()); err == nil {
			t.Errorf("%s: an external caller acted as the bootstrap admin", start)
		}
		// The file is only read once.
		if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
		if start == "restart" {
			internal := external
			internal.Caller.External = false
			if _, err := m.Replace(t.Context(), internal, m.Current()); err != nil {
				t.Errorf("the bootstrap admin lost their override: %v", err)
			}
		}
	}
}
