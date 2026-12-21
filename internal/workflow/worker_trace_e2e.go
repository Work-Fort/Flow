// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package workflow

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// IssueTraceCapability is the test-only issuer of append capabilities. Flow v1
// has no production issuer: it cannot yet tell which spawn is calling, so the
// capability cannot reach a worker. This exists only in e2e builds.
func (s *Service) IssueTraceCapability(ctx context.Context, itemID string) (string, error) {
	att, err := s.store.LiveWorkerTraceAttempt(ctx, itemID)
	if err != nil {
		return "", fmt.Errorf("no open trace attempt: %w", err)
	}
	capability := "e2e-" + rand.Text() + rand.Text()
	if err := s.store.SetWorkerTraceCapability(ctx, att.AttemptID, TraceCapabilityHash(capability)); err != nil {
		return "", err
	}
	return capability, nil
}

// SetTracePolicy stores a worker trace policy (e2e only: production turns it
// on in the database).
func (s *Service) SetTracePolicy(ctx context.Context, p *domain.WorkerTracePolicy) error {
	return s.store.PutWorkerTracePolicy(ctx, p)
}

// PruneTracesAt deletes the traces that are expired at now (e2e only).
func (s *Service) PruneTracesAt(ctx context.Context, now time.Time) (int, error) {
	return s.store.PruneWorkerTraces(ctx, now)
}
