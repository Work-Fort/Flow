// SPDX-License-Identifier: GPL-2.0-only
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Sink receives durable audit events from Flow for tamper-evident storage.
type Sink interface {
	Append(ctx context.Context, e *domain.AuditEvent) error
	Close() error
}

// Target persists pre-chained, serialized audit records to a backing medium.
type Target interface {
	WriteRecord(ctx context.Context, rec Record, rawJSON []byte) error
	Close() error
}

// ChainSink maintains a monotonic SHA-256 hash chain across concurrent Append
// calls and fans each chained record out to all configured WORM targets.
type ChainSink struct {
	mu       sync.Mutex
	seq      uint64
	prevHash string
	targets  []Target
}

// NewChainSink constructs a ChainSink resuming after startSeq with prevHash
// (pass 0, GenesisHash when starting a fresh chain).
func NewChainSink(startSeq uint64, prevHash string, targets ...Target) *ChainSink {
	if prevHash == "" {
		prevHash = GenesisHash
	}
	var filtered []Target
	for _, t := range targets {
		if t != nil {
			filtered = append(filtered, t)
		}
	}
	return &ChainSink{
		seq:      startSeq,
		prevHash: prevHash,
		targets:  filtered,
	}
}

// Append computes the next chained Record and writes it to every target.
func (s *ChainSink) Append(ctx context.Context, e *domain.AuditEvent) error {
	if e == nil {
		return errors.New("audit sink: nil event")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.targets) == 0 {
		return nil
	}

	nextSeq := s.seq + 1
	hash, err := ComputeHash(nextSeq, s.prevHash, *e)
	if err != nil {
		return fmt.Errorf("audit sink compute hash: %w", err)
	}
	evCopy := *e
	rec := Record{
		Seq:      nextSeq,
		PrevHash: s.prevHash,
		Hash:     hash,
		Event:    evCopy,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("audit sink marshal record: %w", err)
	}

	var errs []error
	wroteAny := false
	for _, t := range s.targets {
		if wErr := t.WriteRecord(ctx, rec, raw); wErr != nil {
			errs = append(errs, wErr)
		} else {
			wroteAny = true
		}
	}
	if wroteAny {
		s.seq = nextSeq
		s.prevHash = hash
	}
	return errors.Join(errs...)
}

// Close closes all configured targets.
func (s *ChainSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var errs []error
	for _, t := range s.targets {
		if err := t.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
