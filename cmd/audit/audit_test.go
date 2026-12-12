// SPDX-License-Identifier: GPL-2.0-only
package audit_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	auditcmd "github.com/Work-Fort/Flow/cmd/audit"
	internalaudit "github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAuditVerifyCmd_ValidAndTampered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	ft, seq, head, err := internalaudit.OpenFileTarget(path)
	if err != nil {
		t.Fatalf("OpenFileTarget: %v", err)
	}
	sink := internalaudit.NewChainSink(seq, head, ft)
	for i, ty := range []domain.AuditEventType{domain.AuditEventAgentClaimed, domain.AuditEventAgentReleased} {
		if err := sink.Append(context.Background(), &domain.AuditEvent{
			ID:         "ae_" + string(rune('a'+i)),
			OccurredAt: time.Date(2026, 12, 12, 11, i, 0, 0, time.UTC),
			Type:       ty,
			AgentID:    "a_1",
			WorkflowID: "wf_1",
		}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	_ = sink.Close()

	var out bytes.Buffer
	cmd := auditcmd.NewCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"verify", path})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("verify valid file: %v", err)
	}
	if !strings.Contains(out.String(), "audit chain OK") || !strings.Contains(out.String(), "2 records") {
		t.Errorf("unexpected stdout: %q", out.String())
	}

	raw, _ := os.ReadFile(path)
	tampered := strings.Replace(string(raw), `"a_1"`, `"a_tampered"`, 1)
	_ = os.WriteFile(path, []byte(tampered), 0600)

	cmdBad := auditcmd.NewCmd()
	cmdBad.SetArgs([]string{"verify", path})
	if err := cmdBad.Execute(); err == nil {
		t.Fatal("expected verify to fail on tampered file")
	}
}
