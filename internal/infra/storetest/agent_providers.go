// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AgentProvider returns a valid provider that uses id as its name.
func AgentProvider(id string) *domain.AgentProvider {
	return &domain.AgentProvider{ID: id, Name: "name-" + id, Kind: domain.AgentProviderOpenAICompatible, Model: "m",
		BaseURL: "http://localhost:1/v1", CACert: "pem", Secret: domain.Secret("secret-" + id), Generation: 1}
}

// RunAgentProviders runs the AgentProviderStore contract tests.
func RunAgentProviders(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	create := func(t *testing.T, s domain.Store, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := s.CreateAgentProvider(ctx, AgentProvider(id)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// wantDefault also checks that there is no other default.
	wantDefault := func(t *testing.T, s domain.Store, want string) {
		t.Helper()
		list, err := s.ListAgentProviders(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range list {
			if p.IsDefault {
				got = append(got, p.ID)
			}
		}
		if len(got) != 1 || got[0] != want {
			t.Fatalf("defaults = %v, want %s", got, want)
		}
	}

	t.Run("round trip", func(t *testing.T) {
		s := open(t)
		if list, err := s.ListAgentProviders(ctx); err != nil || len(list) != 0 {
			t.Fatalf("empty list = %v, %v", list, err)
		}
		p := AgentProvider("b")
		p.Kind, p.Auth = domain.AgentProviderAnthropic, domain.AgentProviderAuthBearer
		if err := s.CreateAgentProvider(ctx, p); err != nil {
			t.Fatal(err)
		}
		create(t, s, "a")
		got, err := s.GetAgentProvider(ctx, "b")
		if err != nil || got.UpdatedAt.IsZero() || !got.UpdatedAt.Equal(p.UpdatedAt) {
			t.Fatalf("get = %+v, %v", got, err)
		}
		got.CreatedAt, got.UpdatedAt = p.CreatedAt, p.UpdatedAt
		if !reflect.DeepEqual(got, p) {
			t.Fatalf("got %+v, want %+v", got, p)
		}
		if list, err := s.ListAgentProviders(ctx); err != nil || len(list) != 2 || list[0].ID != "a" {
			t.Fatalf("list = %v, %v; want it sorted by name", list, err)
		}
		dup := AgentProvider("c")
		dup.Name = p.Name
		if err := s.CreateAgentProvider(ctx, dup); !errors.Is(err, domain.ErrAlreadyExists) {
			t.Fatalf("used name: %v", err)
		}
	})

	t.Run("update", func(t *testing.T) {
		s := open(t)
		create(t, s, "a", "b")
		before, err := s.GetAgentProvider(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}
		model, secret := "m2", domain.Secret("new")
		empty := "" // the test certificate is not a real one
		got, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{Model: &model, CACert: &empty})
		if err != nil || got.Model != "m2" || got.Secret != "secret-a" || got.Generation != 1 || !got.UpdatedAt.After(before.UpdatedAt) {
			t.Fatalf("new model = %+v, %v; want the same secret and generation", got, err)
		}
		if _, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{Secret: &secret}); err != nil {
			t.Fatal(err)
		}
		if got, err = s.GetAgentProvider(ctx, "a"); err != nil || got.Secret != "new" || got.Generation != 2 || got.Model != "m2" || !got.IsDefault {
			t.Fatalf("new secret = %+v, %v; want generation 2", got, err)
		}
		if _, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{Model: &empty}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("invalid: %v", err)
		}
		gw := AgentProvider("gw")
		gw.Kind, gw.Auth, gw.CACert = domain.AgentProviderAnthropic, domain.AgentProviderAuthAPIKey, ""
		if err := s.CreateAgentProvider(ctx, gw); err != nil {
			t.Fatal(err)
		}
		bearer := domain.AgentProviderAuthBearer
		if _, err := s.UpdateAgentProvider(ctx, "gw", &domain.AgentProviderPatch{Auth: &bearer}); err != nil {
			t.Fatal(err)
		}
		if got, err = s.GetAgentProvider(ctx, "gw"); err != nil || got.Auth != bearer || got.Secret != "secret-gw" || got.BaseURL != gw.BaseURL {
			t.Fatalf("new auth = %+v, %v", got, err)
		}
		used := "name-b"
		if _, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{Name: &used}); !errors.Is(err, domain.ErrAlreadyExists) {
			t.Fatalf("used name: %v", err)
		}
		if _, err := s.UpdateAgentProvider(ctx, "x", &domain.AgentProviderPatch{Model: &model}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing: %v", err)
		}
	})

	t.Run("default and delete", func(t *testing.T) {
		s := open(t)
		create(t, s, "a", "b")
		wantDefault(t, s, "a")
		if err := s.DeleteAgentProvider(ctx, "a"); !errors.Is(err, domain.ErrHasDependencies) {
			t.Fatalf("delete the default: %v", err)
		}
		if err := s.SetDefaultAgentProvider(ctx, "x"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing default: %v", err)
		}
		wantDefault(t, s, "a")
		for range 2 {
			if err := s.SetDefaultAgentProvider(ctx, "b"); err != nil {
				t.Fatal(err)
			}
			wantDefault(t, s, "b")
		}
		for _, id := range []string{"a", "b"} { // the last one may go, though it is the default
			if err := s.DeleteAgentProvider(ctx, id); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetAgentProvider(ctx, id); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("after delete: %v", err)
			}
		}
		if err := s.DeleteAgentProvider(ctx, "a"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("second delete: %v", err)
		}
		create(t, s, "c")
		wantDefault(t, s, "c")
	})

	t.Run("simultaneous", func(t *testing.T) {
		s := open(t)
		errs := make([]error, 4)
		var wg sync.WaitGroup
		for i, id := range []string{"a", "b", "c", "d"} {
			wg.Go(func() { errs[i] = s.CreateAgentProvider(ctx, AgentProvider(id)) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		list, err := s.ListAgentProviders(ctx)
		if err != nil || len(list) != 4 {
			t.Fatalf("list = %v, %v", list, err)
		}
		for i, p := range list {
			wg.Go(func() { errs[i] = s.SetDefaultAgentProvider(ctx, p.ID) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		defaults := 0
		list, _ = s.ListAgentProviders(ctx)
		for _, p := range list {
			if p.IsDefault {
				defaults++
			}
		}
		if defaults != 1 {
			t.Fatalf("%d defaults", defaults)
		}
	})
}
