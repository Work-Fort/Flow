// SPDX-License-Identifier: GPL-2.0-only
package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPolicyCheckCmd(t *testing.T) {
	dir := t.TempDir()
	polPath := filepath.Join(dir, "permissions.hujson")
	testsPass := filepath.Join(dir, "flow-tests-pass.hujson")
	testsFail := filepath.Join(dir, "flow-tests-fail.hujson")

	if err := os.WriteFile(polPath, []byte(`{
		"groups": {"admin": ["alice"]},
		"flow": [{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]}]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(testsPass, []byte(`{
		"tests": [
			{"name": "alice allow", "username": "alice", "project": "flow", "capability": "project:write", "expect": "allow"},
			{"name": "bob deny", "username": "bob", "project": "flow", "capability": "project:read", "expect": "deny"}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(testsFail, []byte(`{
		"tests": [
			{"name": "bob wrong expect", "username": "bob", "project": "flow", "capability": "project:read", "expect": "allow"}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := NewCmd()
	cmd.SetArgs([]string{"check", polPath, testsPass})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("expected policy check to pass, got %v", err)
	}

	cmdFail := NewCmd()
	cmdFail.SetArgs([]string{"check", polPath, testsFail})
	if err := cmdFail.Execute(); err == nil {
		t.Fatal("expected policy check to fail on failing assertion")
	}
}
