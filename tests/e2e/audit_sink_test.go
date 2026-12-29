// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func TestAuditSink_FileAndCLIVerify(t *testing.T) {
	sinkPath := filepath.Join(t.TempDir(), "audit.jsonl")
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--audit-sink-file", sinkPath))
	defer env.Cleanup(t)

	env.Hive.SeedPoolAgent("a_sink_001", "agent-sink-1", "team-audit")

	tok := env.Daemon.SignJWT("svc-001", "flow-e2e", "Flow E2E", "service")
	c := harness.NewClient(env.Daemon.BaseURL(), tok)

	if status, body, err := c.PostJSON("/v1/scheduler/_diag/claim", map[string]any{
		"role": "reviewer", "project": "flow",
		"workflow_id": "wf-sink-1", "lease_ttl_seconds": 60,
	}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("claim: status=%d err=%v body=%s", status, err, body)
	}

	if status, body, err := c.PostJSON("/v1/scheduler/_diag/release", map[string]any{
		"agent_id": "a_sink_001", "workflow_id": "wf-sink-1",
	}, nil); err != nil {
		t.Fatalf("release: %v", err)
	} else if status != http.StatusOK && status != http.StatusNoContent {
		t.Fatalf("release status=%d body=%s", status, body)
	}

	verifyCmd := exec.Command(env.Daemon.Binary(), "audit", "verify", sinkPath)
	out, err := verifyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("flow audit verify failed: %v\noutput: %s", err, out)
	}
	if !strings.Contains(string(out), "audit chain OK") {
		t.Errorf("unexpected verify output: %q", string(out))
	}

	// The totals of storage usage say that they lack the audit archive.
	var usage struct {
		Incomplete       bool            `json:"incomplete"`
		IncompleteReason string          `json:"incomplete_reason"`
		FortTotals       json.RawMessage `json:"fort_totals"`
	}
	if status, body, err := c.GetJSON("/v1/storage/usage", &usage); err != nil || status != http.StatusOK ||
		!usage.Incomplete || usage.IncompleteReason != "STORAGE_INCOMPLETE_REASON_NOT_MEASURED" || usage.FortTotals == nil {
		t.Errorf("storage usage: status=%d err=%v body=%s", status, err, body)
	}

	raw, err := os.ReadFile(sinkPath)
	if err != nil {
		t.Fatalf("read audit sink file: %v", err)
	}
	tampered := strings.Replace(string(raw), `"a_sink_001"`, `"evil_agent"`, 1)
	if tampered == string(raw) {
		t.Fatal("expected sink file to contain a_sink_001")
	}
	if err := os.WriteFile(sinkPath, []byte(tampered), 0600); err != nil {
		t.Fatalf("write tampered sink: %v", err)
	}

	failCmd := exec.Command(env.Daemon.Binary(), "audit", "verify", sinkPath)
	if out, err := failCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected tampered audit verify to fail, output: %s", out)
	}
}

func TestDaemon_RejectsS3SecretCLIFlag(t *testing.T) {
	bin := os.Getenv("FLOW_BINARY")
	if bin == "" {
		bin = "../../build/flow"
	}
	cmd := exec.Command(bin, "daemon", "--audit-s3-secret-key=not-allowed-in-argv")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected daemon --audit-s3-secret-key to fail, succeeded with: %s", out)
	}
	if !strings.Contains(string(out), "unknown flag") {
		t.Errorf("expected unknown flag error, got: %s", out)
	}
}

func TestDaemon_RejectsNexusTokenCLIFlag(t *testing.T) {
	bin := os.Getenv("FLOW_BINARY")
	if bin == "" {
		bin = "../../build/flow"
	}
	cmd := exec.Command(bin, "daemon", "--nexus-token=not-allowed-in-argv")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected daemon --nexus-token to fail, succeeded with: %s", out)
	}
	if !strings.Contains(string(out), "unknown flag") {
		t.Errorf("expected unknown flag error, got: %s", out)
	}
}
