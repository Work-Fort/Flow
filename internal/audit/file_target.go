// SPDX-License-Identifier: GPL-2.0-only
package audit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// FileTarget writes hash-chained audit records to an append-only local JSONL
// file, syncing every write to disk.
type FileTarget struct {
	mu   sync.Mutex
	file *os.File
}

// OpenFileTarget opens path for append-only JSONL writes. If path already exists
// and is non-empty, OpenFileTarget validates its entire hash chain before
// returning the last sequence number and head hash so appending resumes safely
// (or fails closed if the log was tampered with or truncated).
func OpenFileTarget(path string) (*FileTarget, uint64, string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, 0, "", fmt.Errorf("create audit sink dir: %w", err)
	}

	var lastSeq uint64
	headHash := GenesisHash

	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		res, vErr := VerifyPath(path, VerifyOptions{})
		if vErr != nil {
			return nil, 0, "", fmt.Errorf("verify existing audit sink %q: %w", path, vErr)
		}
		lastSeq = res.LastSeq
		headHash = res.HeadHash
	} else if err != nil && !os.IsNotExist(err) {
		return nil, 0, "", fmt.Errorf("stat audit sink %q: %w", path, err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, 0, "", fmt.Errorf("open audit sink %q: %w", path, err)
	}
	return &FileTarget{file: f}, lastSeq, headHash, nil
}

// WriteRecord appends rawJSON followed by a newline and syncs the file descriptor.
func (t *FileTarget) WriteRecord(_ context.Context, _ Record, rawJSON []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.file == nil {
		return fmt.Errorf("file target closed")
	}
	line := make([]byte, len(rawJSON)+1)
	copy(line, rawJSON)
	line[len(rawJSON)] = '\n'

	if _, err := t.file.Write(line); err != nil {
		return fmt.Errorf("write audit record: %w", err)
	}
	if err := t.file.Sync(); err != nil {
		return fmt.Errorf("sync audit record: %w", err)
	}
	return nil
}

// Close closes the underlying file.
func (t *FileTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.file == nil {
		return nil
	}
	err := t.file.Close()
	t.file = nil
	return err
}
