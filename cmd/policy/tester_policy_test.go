// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const examples = "../../docs/examples/"

func check(args ...string) (string, error) {
	var stderr bytes.Buffer
	cmd := NewCmd()
	cmd.SetArgs(append([]string{"check"}, args...))
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	return stderr.String(), err
}

func TestTesterPolicyExample(t *testing.T) {
	stderr, err := check(examples+"tester-policy.hujson", examples+"tester-policy-tests.hujson")
	if err != nil || stderr != "" {
		t.Fatalf("example: %v, stderr %q", err, stderr)
	}

	// The tests notice a rule that also reaches testers, and check warns.
	src, err := os.ReadFile(examples + "tester-policy.hujson")
	if err != nil {
		t.Fatal(err)
	}
	open := strings.Replace(string(src), `"principals": ["group:team"]`, `"principals": ["*"]`, 1)
	path := filepath.Join(t.TempDir(), "open.hujson")
	if err := os.WriteFile(path, []byte(open), 0o600); err != nil {
		t.Fatal(err)
	}
	stderr, err = check(path, examples+"tester-policy-tests.hujson")
	if err == nil || !strings.Contains(stderr, "WARNING: flow[0] (team) grants") {
		t.Fatalf("open policy: %v, stderr %q", err, stderr)
	}
}
