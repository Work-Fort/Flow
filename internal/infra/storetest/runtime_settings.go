// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunRuntimeSettings runs the RuntimeSettingsStore contract tests.
func RunRuntimeSettings(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	at := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	never := func(domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error) {
		t.Error("decide was called without settings")
		return nil, nil
	}
	if _, err := s.GetRuntimeSettings(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("before the seed: %v", err)
	}
	if _, _, err := s.ChangeRuntimeSettings(ctx, never); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("change before the seed: %v", err)
	}
	if _, err := s.SeedRuntimeSettings(ctx, domain.RuntimeSettings{AutoSwitch: "bad"}, nil, at); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad seed: %v", err)
	}
	if _, err := s.GetRuntimeSettings(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("a bad seed was stored: %v", err)
	}

	if _, err := s.SeedRuntimeSettings(ctx, domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOff, Nexus: domain.NexusSettings{URLs: []string{"http://u:p@h"}}}, nil, at); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad nexus seed: %v", err)
	}

	// Of simultaneous seeds one wins. Everything off counts as seeded.
	off := domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOff}
	var wg sync.WaitGroup
	won := make([]bool, 5)
	errs := make([]error, len(won))
	for i := range won {
		wg.Go(func() { won[i], errs[i] = s.SeedRuntimeSettings(ctx, off, nil, at) })
	}
	wg.Wait()
	seeds := 0
	for _, w := range won {
		if w {
			seeds++
		}
	}
	if err := errors.Join(errs...); err != nil || seeds != 1 {
		t.Fatalf("%d seeds, %v", seeds, err)
	}
	if again, err := s.SeedRuntimeSettings(ctx, domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOn, WakeController: true}, nil, at); err != nil || again {
		t.Fatalf("seeded again: %v, %v", again, err)
	}
	want := func(w domain.RuntimeSettingsState) {
		t.Helper()
		if got, err := s.GetRuntimeSettings(ctx); err != nil || !reflect.DeepEqual(*got, w) {
			t.Fatalf("got %+v, %v; want %+v", got, err, w)
		}
	}
	want(domain.RuntimeSettingsState{Settings: off, Revision: 1, UpdatedAt: at, NexusSeeded: true, WorkerTimeoutSeeded: true})
	events := func(n int) {
		t.Helper()
		if list, err := s.ListAuditEventsByAgent(ctx, "alice"); err != nil || len(list) != n {
			t.Fatalf("%d audit events, %v; want %d", len(list), err, n)
		}
	}

	all := domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchDryRun, WakeController: true, AdvertiseNotificationPath: true, WorkerTimeoutSeconds: math.MaxUint32, Nexus: nexusSettings083()}
	event := func(id string) *domain.AuditEvent {
		return &domain.AuditEvent{ID: id, Type: domain.AuditEventRuntimeSettingsUpdated, AgentID: "alice"}
	}
	later := at.Add(time.Hour)
	st, ev, err := s.ChangeRuntimeSettings(ctx, func(cur domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error) {
		if cur.Revision != 1 || !cur.Settings.Equal(off) {
			t.Errorf("decide got %+v", cur)
		}
		return &domain.RuntimeSettingsUpdate{Settings: all, UpdatedAt: later, UpdatedBy: "alice", Audit: event("ae_1")}, nil
	})
	second := domain.RuntimeSettingsState{Settings: all, Revision: 2, UpdatedAt: later, UpdatedBy: "alice", NexusSeeded: true, WorkerTimeoutSeeded: true}
	if err != nil || !reflect.DeepEqual(*st, second) || ev == nil {
		t.Fatalf("change = %+v, %v, %v", st, ev, err)
	}
	want(second)
	events(1)

	// Nothing is stored without an update, after an error, or if the audit event
	// can't be stored (its ID is taken).
	if st, ev, err := s.ChangeRuntimeSettings(ctx, func(domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error) { return nil, nil }); err != nil || ev != nil || !reflect.DeepEqual(*st, second) {
		t.Fatalf("no change = %+v, %v, %v", st, ev, err)
	}
	if _, _, err := s.ChangeRuntimeSettings(ctx, func(domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error) {
		return nil, domain.ErrStaleRevision
	}); !errors.Is(err, domain.ErrStaleRevision) {
		t.Fatalf("refused change: %v", err)
	}
	if _, _, err := s.ChangeRuntimeSettings(ctx, func(domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error) {
		return &domain.RuntimeSettingsUpdate{Settings: off, UpdatedAt: later, UpdatedBy: "alice", Audit: event("ae_1")}, nil
	}); err == nil {
		t.Fatal("a change without its audit event was stored")
	}
	want(second)
	events(1)

	// Of simultaneous changes of one revision, one is stored.
	on := true
	patch := domain.RuntimeSettingsPatch{ExpectedRevision: 2, AutoSwitch: &[]domain.AutoSwitchMode{domain.AutoSwitchOn}[0], WakeController: &on}
	results := make([]error, 6)
	for i := range results {
		wg.Go(func() {
			_, _, results[i] = s.ChangeRuntimeSettings(ctx, func(cur domain.RuntimeSettingsState) (*domain.RuntimeSettingsUpdate, error) {
				next, err := patch.Apply(cur)
				if err != nil {
					return nil, err
				}
				return &domain.RuntimeSettingsUpdate{Settings: next, UpdatedAt: later, UpdatedBy: "alice", Audit: event("")}, nil
			})
		})
	}
	wg.Wait()
	stored := 0
	for _, err := range results {
		if err == nil {
			stored++
		} else if !errors.Is(err, domain.ErrStaleRevision) {
			t.Error(err)
		}
	}
	if stored != 1 {
		t.Errorf("%d of the simultaneous changes were stored, want 1", stored)
	}
	events(2)
	if got, err := s.GetRuntimeSettings(ctx); err != nil || got.Revision != 3 {
		t.Errorf("after them: %+v, %v", got, err)
	}
}

func nexusSettings083() domain.NexusSettings {
	return domain.NexusSettings{
		VMImage: "localhost/worker:v1", Network: "workers", WorkerShares: []string{"b", "a/x"},
		URLs: []string{"http://b:8377", "http://a:8377"}, DefaultJobsURL: "http://b:8377",
		ScopedJobsURLs:       []domain.NexusJobDestination{{URL: "http://c", Scopes: []string{"prj_1", "ins_1"}}},
		WebhookSubscriptions: []string{"wh_2", "wh_1"},
	}
}

// RunNexusOrigins runs the NexusOriginsStore contract tests.
func RunNexusOrigins(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	at := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	if _, err := s.GetNexusOrigins(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("before the seed: %v", err)
	}
	if _, _, err := s.ChangeNexusOrigins(ctx, func(domain.NexusOriginsState) (*domain.NexusOriginsUpdate, error) {
		t.Error("decide was called without approvals")
		return nil, nil
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("change before the seed: %v", err)
	}
	if done, err := s.ImportWorkerTimeout(ctx, 5400, at); err != nil || done {
		t.Fatalf("import of the worker timeout without settings = %v, %v", done, err)
	}
	if done, err := s.ImportNexusSettings(ctx, domain.NexusSeed{}, at); err != nil || done {
		t.Fatalf("import without settings = %v, %v", done, err)
	}
	set := domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOff, Nexus: nexusSettings083()}
	origins := domain.SeedNexusOrigins(set.Nexus, domain.NexusCredentials{domain.NexusPurposeJobs: {domain.NexusCredentialJobsKey, domain.NexusCredentialClientCertificate}})
	if done, err := s.SeedRuntimeSettings(ctx, set, origins, at); err != nil || !done {
		t.Fatalf("seed = %v, %v", done, err)
	}
	if done, err := s.ImportWorkerTimeout(ctx, 5400, at); err != nil || done {
		t.Fatalf("import of the worker timeout after the seed = %v, %v", done, err)
	}
	if st, err := s.GetRuntimeSettings(ctx); err != nil || !reflect.DeepEqual(st.Settings, set) {
		t.Fatalf("settings = %+v, %v", st, err)
	}
	if done, err := s.ImportNexusSettings(ctx, domain.NexusSeed{}, at); err != nil || done {
		t.Fatalf("import after the seed = %v, %v", done, err)
	}
	first := domain.NexusOriginsState{Origins: origins, Revision: 1, UpdatedAt: at}
	want := func(w domain.NexusOriginsState) {
		t.Helper()
		if got, err := s.GetNexusOrigins(ctx); err != nil || !reflect.DeepEqual(*got, w) {
			t.Fatalf("got %+v, %v; want %+v", got, err, w)
		}
	}
	want(first)
	change := func(id string, list []domain.TrustedNexusOrigin) (*domain.NexusOriginsState, *domain.AuditEvent, error) {
		return s.ChangeNexusOrigins(ctx, func(cur domain.NexusOriginsState) (*domain.NexusOriginsUpdate, error) {
			return &domain.NexusOriginsUpdate{Origins: list, UpdatedAt: at.Add(time.Hour), UpdatedBy: "alice",
				Audit: &domain.AuditEvent{ID: id, Type: domain.AuditEventNexusOriginsUpdated, AgentID: "alice"}}, nil
		})
	}
	second := domain.NexusOriginsState{Origins: origins[1:], Revision: 2, UpdatedAt: at.Add(time.Hour), UpdatedBy: "alice"}
	if st, ev, err := change("ae_1", origins[1:]); err != nil || ev == nil || !reflect.DeepEqual(*st, second) {
		t.Fatalf("change = %+v, %v, %v", st, ev, err)
	}
	want(second)
	if _, _, err := change("ae_1", nil); err == nil {
		t.Fatal("a change without its audit event was stored")
	}
	want(second)
}
