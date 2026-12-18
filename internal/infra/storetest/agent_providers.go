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
		if err != nil || got.UpdatedAt.IsZero() || !got.UpdatedAt.Equal(p.UpdatedAt) || !got.StatusChangedAt.Equal(p.StatusChangedAt) {
			t.Fatalf("get = %+v, %v", got, err)
		}
		got.CreatedAt, got.UpdatedAt, got.StatusChangedAt = p.CreatedAt, p.UpdatedAt, p.StatusChangedAt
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
		if err != nil || got.Model != "m2" || got.Secret != "secret-a" || got.Generation != 2 || !got.UpdatedAt.After(before.UpdatedAt) {
			t.Fatalf("new model = %+v, %v; want the same secret, and generation 2 for the certificate", got, err)
		}
		if _, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{Secret: &secret}); err != nil {
			t.Fatal(err)
		}
		if got, err = s.GetAgentProvider(ctx, "a"); err != nil || got.Secret != "new" || got.Generation != 3 || got.Model != "m2" || !got.IsDefault {
			t.Fatalf("new secret = %+v, %v; want generation 3", got, err)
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

	t.Run("rejected key", func(t *testing.T) {
		s := open(t)
		create(t, s, "a", "b")
		mark := func(id string, generation int64, want bool) {
			t.Helper()
			if got, err := s.SetAgentProviderStatus(ctx, id, generation, domain.AgentProviderKeyRejected); err != nil || got != want {
				t.Fatalf("mark %s at %d = %v, %v; want %v", id, generation, got, err, want)
			}
		}
		status := func(id string, want domain.AgentProviderStatus) *domain.AgentProvider {
			t.Helper()
			p, err := s.GetAgentProvider(ctx, id)
			if err != nil || p.Status != want {
				t.Fatalf("%s = %+v, %v; want %s", id, p, err, want)
			}
			return p
		}
		created := status("a", domain.AgentProviderReady)
		if !created.StatusChangedAt.Equal(created.CreatedAt) {
			t.Errorf("status changed at %v, created at %v", created.StatusChangedAt, created.CreatedAt)
		}
		mark("x", 1, false)
		mark("a", 0, false)
		status("a", domain.AgentProviderReady)
		mark("a", 1, true)
		rejected := status("a", domain.AgentProviderKeyRejected)
		if rejected.StatusChangedAt.Before(created.StatusChangedAt) || !rejected.UpdatedAt.Equal(created.UpdatedAt) {
			t.Errorf("rejected = %+v", rejected)
		}
		mark("a", 1, false)
		status("b", domain.AgentProviderReady)
		for _, tc := range []struct {
			generation int64
			want       bool
			status     domain.AgentProviderStatus
		}{{0, false, domain.AgentProviderKeyRejected}, {1, true, domain.AgentProviderReady}, {1, false, domain.AgentProviderReady}} {
			if got, err := s.SetAgentProviderStatus(ctx, "a", tc.generation, domain.AgentProviderReady); err != nil || got != tc.want {
				t.Fatalf("ready at %d = %v, %v; want %v", tc.generation, got, err, tc.want)
			}
			status("a", tc.status)
		}
		mark("a", 1, true)

		name, empty, secret := "renamed", "", domain.Secret("new")
		if _, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{CACert: &empty}); err != nil {
			t.Fatal(err)
		}
		status("a", domain.AgentProviderReady) // the test certificate had to go anyway
		mark("a", 2, true)
		rejected = status("a", domain.AgentProviderKeyRejected)
		if err := s.SetDefaultAgentProvider(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{Name: &name}); err != nil {
			t.Fatal(err)
		}
		if p := status("a", domain.AgentProviderKeyRejected); !p.StatusChangedAt.Equal(rejected.StatusChangedAt) {
			t.Error("renaming changed the time of the rejection")
		}
		if _, err := s.UpdateAgentProvider(ctx, "a", &domain.AgentProviderPatch{Secret: &secret}); err != nil {
			t.Fatal(err)
		}
		if p := status("a", domain.AgentProviderReady); !p.StatusChangedAt.Equal(p.UpdatedAt) {
			t.Errorf("ready = %+v", p)
		}
		mark("a", 2, false) // an older worker
		status("a", domain.AgentProviderReady)
	})

	t.Run("sign-in", func(t *testing.T) {
		s := open(t)
		p := &domain.AgentProvider{ID: "si", Name: "claude-sub", Kind: domain.AgentProviderClaude, Model: "m"}
		if err := s.CreateAgentProvider(ctx, p); err != nil {
			t.Fatal(err)
		}
		if p.Status != domain.AgentProviderSignInRequired {
			t.Fatalf("new sign-in provider status = %s, want %s", p.Status, domain.AgentProviderSignInRequired)
		}
		got, err := s.GetAgentProvider(ctx, "si")
		if err != nil || got.Status != domain.AgentProviderSignInRequired || got.Generation != 0 {
			t.Fatalf("get = %+v, %v", got, err)
		}
		name, model := "claude-renamed", "m2"
		got, err = s.UpdateAgentProvider(ctx, "si", &domain.AgentProviderPatch{Name: &name, Model: &model})
		if err != nil || got.Status != domain.AgentProviderSignInRequired || got.Generation != 0 || got.Name != name || got.Model != model {
			t.Fatalf("update = %+v, %v; want status and generation unchanged", got, err)
		}
		before := got.UpdatedAt
		got, err = s.MarkAgentProviderSignedIn(ctx, "si")
		if err != nil || got.Status != domain.AgentProviderReady || got.Generation != 1 || !got.UpdatedAt.After(before) || !got.StatusChangedAt.Equal(got.UpdatedAt) {
			t.Fatalf("signed in = %+v, %v", got, err)
		}
		if stored, err := s.GetAgentProvider(ctx, "si"); err != nil || stored.Status != domain.AgentProviderReady || stored.Generation != 1 || !stored.UpdatedAt.Equal(got.UpdatedAt) {
			t.Fatalf("stored = %+v, %v", stored, err)
		}
		if changed, err := s.SetAgentProviderStatus(ctx, "si", 1, domain.AgentProviderSignInRequired); err != nil || !changed {
			t.Fatalf("rejected sign-in: %v, %v", changed, err)
		}
		model = "m3"
		if got, err = s.UpdateAgentProvider(ctx, "si", &domain.AgentProviderPatch{Model: &model}); err != nil || got.Status != domain.AgentProviderSignInRequired || got.Generation != 1 {
			t.Fatalf("update after rejection = %+v, %v; want sign_in_required kept", got, err)
		}
		if got, err = s.MarkAgentProviderSignedIn(ctx, "si"); err != nil || got.Generation != 2 || got.Status != domain.AgentProviderReady {
			t.Fatalf("signed in again = %+v, %v", got, err)
		}
		create(t, s, "key")
		if _, err := s.MarkAgentProviderSignedIn(ctx, "key"); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("API-key provider signed in: %v", err)
		}
		if k, err := s.GetAgentProvider(ctx, "key"); err != nil || k.Generation != 1 || k.Status != domain.AgentProviderReady {
			t.Fatalf("API-key provider = %+v, %v", k, err)
		}
		if _, err := s.MarkAgentProviderSignedIn(ctx, "missing"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing provider signed in: %v", err)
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
