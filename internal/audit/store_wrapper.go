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

// CreateFirstPolicyRevision also appends the revision's audit event to the sink.
func (s *storeWithSink) CreateFirstPolicyRevision(ctx context.Context, rev *domain.PolicyRevision, event *domain.AuditEvent) error {
	err := s.Store.CreateFirstPolicyRevision(ctx, rev, event)
	if err == nil {
		s.appendCommitted(ctx, event)
	}
	return err
}

// The changes of ceremonies, reported advisories, setup grants and runtime settings are audited in their own transaction. Like an import,
// they are already committed when the sink fails.

func (s *storeWithSink) ReportTemplateAdvisory(ctx context.Context, templateID, advisoryID string, event *domain.AuditEvent) (bool, error) {
	first, err := s.Store.ReportTemplateAdvisory(ctx, templateID, advisoryID, event)
	if first {
		s.appendCommitted(ctx, event)
	}
	return first, err
}

func (s *storeWithSink) CreateCeremony(ctx context.Context, rec *domain.CeremonyRecord, check func(*domain.CeremonyFacts) error) error {
	err := s.Store.CreateCeremony(ctx, rec, check)
	if err == nil {
		s.appendCommitted(ctx, rec.Audit)
	}
	return err
}

func (s *storeWithSink) UpdateCeremony(ctx context.Context, id, receiptKey string, decide func(*domain.CeremonyRecord, *domain.CeremonyFacts) error) (*domain.CeremonyRecord, bool, error) {
	rec, changed, err := s.Store.UpdateCeremony(ctx, id, receiptKey, decide)
	if changed {
		s.appendCommitted(ctx, rec.Audit)
	}
	return rec, changed, err
}

func (s *storeWithSink) SetCeremonyRegistry(ctx context.Context, r *domain.CeremonyRegistry, audit *domain.AuditEvent) error {
	err := s.Store.SetCeremonyRegistry(ctx, r, audit)
	if err == nil {
		s.appendCommitted(ctx, audit)
	}
	return err
}

func (s *storeWithSink) ChangeRuntimeSettings(ctx context.Context, decide func(domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error)) (*domain.RuntimeSettingsState, *domain.AuditEvent, error) {
	st, event, err := s.Store.ChangeRuntimeSettings(ctx, decide)
	if err == nil && event != nil {
		s.appendCommitted(ctx, event)
	}
	return st, event, err
}

func (s *storeWithSink) ChangeNexusOrigins(ctx context.Context, decide func(domain.NexusOriginsState) (*domain.NexusOriginsUpdate, error)) (*domain.NexusOriginsState, *domain.AuditEvent, error) {
	st, event, err := s.Store.ChangeNexusOrigins(ctx, decide)
	if err == nil && event != nil {
		s.appendCommitted(ctx, event)
	}
	return st, event, err
}

func (s *storeWithSink) ChangeSetupGrantRules(ctx context.Context, in domain.SetupGrantRuleChange) (string, *domain.AuditEvent, error) {
	response, event, err := s.Store.ChangeSetupGrantRules(ctx, in)
	if err == nil && event != nil {
		s.appendCommitted(ctx, event)
	}
	return response, event, err
}

func (s *storeWithSink) SuspendSetupGrantRule(ctx context.Context, in domain.SetupGrantSuspend) (bool, error) {
	done, err := s.Store.SuspendSetupGrantRule(ctx, in)
	if done {
		s.appendCommitted(ctx, in.Audit)
	}
	return done, err
}

func (s *storeWithSink) IssueSetupGrant(ctx context.Context, in domain.SetupGrantIssue) (domain.SetupGrantState, bool, error) {
	state, issued, err := s.Store.IssueSetupGrant(ctx, in)
	if issued {
		s.appendCommitted(ctx, in.Audit)
	}
	return state, issued, err
}

func (s *storeWithSink) RevokeSetupGrants(ctx context.Context, in domain.SetupGrantRevocation) ([]domain.SetupGrantKey, *domain.AuditEvent, error) {
	revoked, event, err := s.Store.RevokeSetupGrants(ctx, in)
	if err == nil && event != nil {
		s.appendCommitted(ctx, event)
	}
	return revoked, event, err
}

func (s *storeWithSink) appendCommitted(ctx context.Context, e *domain.AuditEvent) {
	if err := s.sink.Append(ctx, e); err != nil {
		log.Error("append a committed event to the audit sink", "type", e.Type, "err", err)
	}
}

func (s *storeWithSink) Close() error {
	return errors.Join(s.sink.Close(), s.Store.Close())
}
