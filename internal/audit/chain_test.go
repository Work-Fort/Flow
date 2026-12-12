// SPDX-License-Identifier: GPL-2.0-only
package audit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

func TestChainSink_FileTarget_RoundTripAndTamperDetection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")

	ft, seq, head, err := audit.OpenFileTarget(path)
	if err != nil {
		t.Fatalf("OpenFileTarget: %v", err)
	}
	sink := audit.NewChainSink(seq, head, ft)

	base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	events := []*domain.AuditEvent{
		{
			ID:         "ae_1",
			OccurredAt: base,
			Type:       domain.AuditEventAgentClaimed,
			AgentID:    "a_1",
			AgentName:  "agent-one",
			WorkflowID: "wf_1",
			Role:       "dev",
			Project:    "flow",
			Payload:    json.RawMessage(`{ "lease": 120 }`),
		},
		{
			ID:         "ae_2",
			OccurredAt: base.Add(15 * time.Second),
			Type:       domain.AuditEventAgentReleased,
			AgentID:    "a_1",
			WorkflowID: "wf_1",
			Project:    "flow",
		},
	}
	ctx := context.Background()
	for _, ev := range events {
		if err := sink.Append(ctx, ev); err != nil {
			t.Fatalf("Append %s: %v", ev.ID, err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	res, err := audit.VerifyPath(path, audit.VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyPath: %v", err)
	}
	if res.Records != 2 || res.FirstSeq != 1 || res.LastSeq != 2 || res.HeadHash == audit.GenesisHash {
		t.Fatalf("unexpected VerifyResult: %+v", res)
	}

	// Resume appending after reopen.
	ft2, seq2, head2, err := audit.OpenFileTarget(path)
	if err != nil {
		t.Fatalf("reopen OpenFileTarget: %v", err)
	}
	if seq2 != 2 || head2 != res.HeadHash {
		t.Fatalf("resume state = (%d, %q), want (2, %q)", seq2, head2, res.HeadHash)
	}
	sink2 := audit.NewChainSink(seq2, head2, ft2)
	if err := sink2.Append(ctx, &domain.AuditEvent{
		ID:         "ae_3",
		OccurredAt: base.Add(30 * time.Second),
		Type:       domain.AuditEventCombinePushReceived,
		AgentID:    "combine",
		WorkflowID: "webhook",
		Project:    "flow",
	}); err != nil {
		t.Fatalf("Append ae_3: %v", err)
	}
	_ = sink2.Close()

	res3, err := audit.VerifyPath(path, audit.VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyPath after resume: %v", err)
	}
	if res3.Records != 3 || res3.LastSeq != 3 {
		t.Fatalf("unexpected VerifyResult after resume: %+v", res3)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3", len(lines))
	}

	// 1) Detect payload / field tampering.
	tampered := append([]string(nil), lines...)
	tampered[1] = strings.Replace(tampered[1], `"a_1"`, `"evil_agent"`, 1)
	tamperedPath := filepath.Join(dir, "tampered.jsonl")
	_ = os.WriteFile(tamperedPath, []byte(strings.Join(tampered, "\n")+"\n"), 0600)
	if _, err := audit.VerifyPath(tamperedPath, audit.VerifyOptions{}); err == nil {
		t.Fatal("expected tampered file to fail verification")
	}

	// OpenFileTarget must also refuse to append onto a tampered file.
	if _, _, _, err := audit.OpenFileTarget(tamperedPath); err == nil {
		t.Fatal("expected OpenFileTarget to fail closed on tampered file")
	}

	// 2) Detect middle line deletion (sequence gap).
	deletedPath := filepath.Join(dir, "deleted.jsonl")
	_ = os.WriteFile(deletedPath, []byte(lines[0]+"\n"+lines[2]+"\n"), 0600)
	if _, err := audit.VerifyPath(deletedPath, audit.VerifyOptions{}); err == nil {
		t.Fatal("expected deleted line to fail verification")
	}

	// 3) Detect reordered lines.
	reorderedPath := filepath.Join(dir, "reordered.jsonl")
	_ = os.WriteFile(reorderedPath, []byte(lines[1]+"\n"+lines[0]+"\n"+lines[2]+"\n"), 0600)
	if _, err := audit.VerifyPath(reorderedPath, audit.VerifyOptions{}); err == nil {
		t.Fatal("expected reordered lines to fail verification")
	}
}

func TestVerifyPath_DirectoryMultiSegment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "all.jsonl")

	ft, seq, head, err := audit.OpenFileTarget(path)
	if err != nil {
		t.Fatalf("OpenFileTarget: %v", err)
	}
	sink := audit.NewChainSink(seq, head, ft)
	for i := 1; i <= 4; i++ {
		if err := sink.Append(context.Background(), &domain.AuditEvent{
			ID:         fmt.Sprintf("ae_%d", i),
			OccurredAt: time.Date(2026, 12, 12, 10, 0, i, 0, time.UTC),
			Type:       domain.AuditEventLeaseRenewed,
			AgentID:    "a_1",
			WorkflowID: "wf_dir",
		}); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	_ = sink.Close()

	raw, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	segDir := filepath.Join(dir, "segments")
	_ = os.MkdirAll(segDir, 0750)
	_ = os.WriteFile(filepath.Join(segDir, "001.jsonl"), []byte(strings.Join(lines[:2], "\n")+"\n"), 0600)
	_ = os.WriteFile(filepath.Join(segDir, "002.jsonl"), []byte(strings.Join(lines[2:], "\n")+"\n"), 0600)

	res, err := audit.VerifyPath(segDir, audit.VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyPath(dir): %v", err)
	}
	if res.Records != 4 || res.FirstSeq != 1 || res.LastSeq != 4 {
		t.Fatalf("unexpected VerifyResult(dir): %+v", res)
	}
}

func TestChainSink_ConcurrentAppendAndWrapStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.jsonl")
	ft, seq, head, err := audit.OpenFileTarget(path)
	if err != nil {
		t.Fatalf("OpenFileTarget: %v", err)
	}
	sink := audit.NewChainSink(seq, head, ft)

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			ev := &domain.AuditEvent{
				ID:         fmt.Sprintf("ae_%d", i),
				OccurredAt: time.Now().UTC(),
				Type:       domain.AuditEventAgentClaimed,
				AgentID:    fmt.Sprintf("a_%d", i),
				WorkflowID: "wf_conc",
				Project:    "flow",
			}
			if err := sink.Append(context.Background(), ev); err != nil {
				t.Errorf("sink.Append %d: %v", i, err)
			}
		}()
	}
	wg.Wait()

	baseStore, err := sqlite.Open("")
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	wrapped := audit.WrapStore(baseStore, sink)
	ev := &domain.AuditEvent{
		Type:       domain.AuditEventAgentReleased,
		AgentID:    "a_wrapped",
		WorkflowID: "wf_wrapped",
		Project:    "flow",
	}
	if err := wrapped.RecordAuditEvent(context.Background(), ev); err != nil {
		t.Fatalf("wrapped.RecordAuditEvent: %v", err)
	}
	if ev.ID == "" || ev.OccurredAt.IsZero() {
		t.Errorf("expected store-populated ID and OccurredAt, got ID=%q OccurredAt=%v", ev.ID, ev.OccurredAt)
	}
	if err := wrapped.Close(); err != nil {
		t.Fatalf("wrapped.Close: %v", err)
	}

	res, err := audit.VerifyPath(path, audit.VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyPath: %v", err)
	}
	if res.Records != workers+1 || res.LastSeq != workers+1 {
		t.Fatalf("Records = %d, want %d", res.Records, workers+1)
	}
}
