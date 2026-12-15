// SPDX-License-Identifier: Apache-2.0
package audit

import (
	"context"
	"errors"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// storeWithSink wraps domain.Store so every RecordAuditEvent call also appends
// the persisted event (with store-populated ID and OccurredAt) to a Sink.
type storeWithSink struct {
	domain.Store
	sink Sink
}

// WrapStore wraps base so RecordAuditEvent records to base and appends to sink.
// If sink is nil, base is returned unchanged.
func WrapStore(base domain.Store, sink Sink) domain.Store {
	if base == nil || sink == nil {
		return base
	}
	return &storeWithSink{Store: base, sink: sink}
}

func (s *storeWithSink) RecordAuditEvent(ctx context.Context, e *domain.AuditEvent) error {
	if err := s.Store.RecordAuditEvent(ctx, e); err != nil {
		return err
	}
	return s.sink.Append(ctx, e)
}

// ImportLocalSeed also appends the seed's audit event to the sink. The import
// is already committed by then, so a sink failure is only logged.
func (s *storeWithSink) ImportLocalSeed(ctx context.Context, seed *domain.LocalSeed) error {
	if err := s.Store.ImportLocalSeed(ctx, seed); err != nil {
		return err
	}
	if err := s.sink.Append(ctx, seed.Audit); err != nil {
		log.Error("append seed import to the audit sink", "err", err)
	}
	return nil
}

func (s *storeWithSink) Close() error {
	return errors.Join(s.sink.Close(), s.Store.Close())
}
