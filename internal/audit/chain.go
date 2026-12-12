// SPDX-License-Identifier: GPL-2.0-only
package audit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// GenesisHash is the 64-character zero prev_hash used for sequence 1.
const GenesisHash = "0000000000000000000000000000000000000000000000000000000000000000"

const maxScanTokenBytes = 4 * 1024 * 1024

// Record is one immutable entry in Flow's SHA-256 hash-chained audit stream.
type Record struct {
	Seq      uint64            `json:"seq"`
	PrevHash string            `json:"prev_hash"`
	Hash     string            `json:"hash"`
	Event    domain.AuditEvent `json:"event"`
}

type canonicalEvent struct {
	ID             string          `json:"id"`
	OccurredAt     string          `json:"occurred_at"`
	Type           string          `json:"type"`
	AgentID        string          `json:"agent_id"`
	AgentName      string          `json:"agent_name,omitempty"`
	WorkflowID     string          `json:"workflow_id"`
	Role           string          `json:"role,omitempty"`
	Project        string          `json:"project,omitempty"`
	LeaseExpiresAt string          `json:"lease_expires_at,omitempty"`
	Payload        json.RawMessage `json:"payload,omitempty"`
}

type hashInput struct {
	Seq      uint64         `json:"seq"`
	PrevHash string         `json:"prev_hash"`
	Event    canonicalEvent `json:"event"`
}

func normalizeEvent(e domain.AuditEvent) (canonicalEvent, error) {
	var lease string
	if !e.LeaseExpiresAt.IsZero() {
		lease = e.LeaseExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	var payload json.RawMessage
	trimmed := bytes.TrimSpace(e.Payload)
	if len(trimmed) > 0 && string(trimmed) != "{}" && string(trimmed) != "null" {
		var buf bytes.Buffer
		if err := json.Compact(&buf, trimmed); err != nil {
			return canonicalEvent{}, fmt.Errorf("compact payload: %w", err)
		}
		payload = json.RawMessage(buf.Bytes())
	}
	var occurred string
	if !e.OccurredAt.IsZero() {
		occurred = e.OccurredAt.UTC().Format(time.RFC3339Nano)
	}
	return canonicalEvent{
		ID:             e.ID,
		OccurredAt:     occurred,
		Type:           string(e.Type),
		AgentID:        e.AgentID,
		AgentName:      e.AgentName,
		WorkflowID:     e.WorkflowID,
		Role:           e.Role,
		Project:        e.Project,
		LeaseExpiresAt: lease,
		Payload:        payload,
	}, nil
}

// ComputeHash returns the hex SHA-256 digest binding seq, prevHash, and canonical event fields.
func ComputeHash(seq uint64, prevHash string, e domain.AuditEvent) (string, error) {
	ce, err := normalizeEvent(e)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(hashInput{
		Seq:      seq,
		PrevHash: prevHash,
		Event:    ce,
	})
	if err != nil {
		return "", fmt.Errorf("marshal hash input: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// VerifyOptions configures chain verification starting point.
// Zero values verify from sequence 1 and GenesisHash.
type VerifyOptions struct {
	StartSeq    uint64
	GenesisHash string
}

// VerifyResult summarizes a verified audit chain.
type VerifyResult struct {
	Records  uint64
	FirstSeq uint64
	LastSeq  uint64
	HeadHash string
}

// VerifyReader validates a JSONL audit chain from r.
func VerifyReader(r io.Reader, opts VerifyOptions) (VerifyResult, error) {
	expectedSeq := opts.StartSeq
	if expectedSeq == 0 {
		expectedSeq = 1
	}
	expectedPrev := opts.GenesisHash
	if expectedPrev == "" {
		expectedPrev = GenesisHash
	}

	res := VerifyResult{HeadHash: expectedPrev}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxScanTokenBytes)

	var lineNum uint64
	for sc.Scan() {
		lineNum++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			return res, fmt.Errorf("line %d: decode record: %w", lineNum, err)
		}
		if rec.Seq != expectedSeq {
			return res, fmt.Errorf("line %d: seq = %d, want %d", lineNum, rec.Seq, expectedSeq)
		}
		if rec.PrevHash != expectedPrev {
			return res, fmt.Errorf("seq %d: prev_hash = %q, want %q", rec.Seq, rec.PrevHash, expectedPrev)
		}
		wantHash, err := ComputeHash(rec.Seq, rec.PrevHash, rec.Event)
		if err != nil {
			return res, fmt.Errorf("seq %d: compute hash: %w", rec.Seq, err)
		}
		if rec.Hash != wantHash {
			return res, fmt.Errorf("seq %d: hash mismatch (got %q, want %q)", rec.Seq, rec.Hash, wantHash)
		}
		if res.Records == 0 {
			res.FirstSeq = rec.Seq
		}
		res.Records++
		res.LastSeq = rec.Seq
		res.HeadHash = rec.Hash
		expectedSeq++
		expectedPrev = rec.Hash
	}
	if err := sc.Err(); err != nil {
		return res, fmt.Errorf("scan stream: %w", err)
	}
	return res, nil
}

// VerifyPath validates a single JSONL file, "-" (stdin), or a directory of
// lexicographically sorted ".jsonl" segment files chained continuously.
func VerifyPath(path string, opts VerifyOptions) (VerifyResult, error) {
	if path == "-" {
		return VerifyReader(os.Stdin, opts)
	}
	info, err := os.Stat(path)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("stat %q: %w", path, err)
	}
	if !info.IsDir() {
		f, err := os.Open(path)
		if err != nil {
			return VerifyResult{}, fmt.Errorf("open %q: %w", path, err)
		}
		defer f.Close()
		return VerifyReader(f, opts)
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return VerifyResult{}, fmt.Errorf("read dir %q: %w", path, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if len(files) == 0 {
		return VerifyResult{}, fmt.Errorf("no .jsonl files found in %q", path)
	}

	curOpts := opts
	if curOpts.StartSeq == 0 {
		curOpts.StartSeq = 1
	}
	if curOpts.GenesisHash == "" {
		curOpts.GenesisHash = GenesisHash
	}

	total := VerifyResult{HeadHash: curOpts.GenesisHash}
	for _, name := range files {
		full := filepath.Join(path, name)
		f, err := os.Open(full)
		if err != nil {
			return total, fmt.Errorf("open %q: %w", full, err)
		}
		part, vErr := VerifyReader(f, curOpts)
		f.Close()
		if vErr != nil {
			return total, fmt.Errorf("%s: %w", name, vErr)
		}
		if part.Records == 0 {
			continue
		}
		if total.Records == 0 {
			total.FirstSeq = part.FirstSeq
		}
		total.Records += part.Records
		total.LastSeq = part.LastSeq
		total.HeadHash = part.HeadHash
		curOpts.StartSeq = part.LastSeq + 1
		curOpts.GenesisHash = part.HeadHash
	}
	return total, nil
}
