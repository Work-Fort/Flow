// SPDX-License-Identifier: GPL-2.0-only
package audit

import (
	"context"
	"errors"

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

func (s *storeWithSink) Close() error {
	return errors.Join(s.sink.Close(), s.Store.Close())
}
