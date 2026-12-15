// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

func TestPolicyRevisions(t *testing.T) {
	s, err := sqlite.Open("")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.GetLatestPolicyRevision(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("latest on empty: %v", err)
	}
	rev := &domain.PolicyRevision{
		GroupsJSON: json.RawMessage(`{"admin":["a"]}`), RulesJSON: json.RawMessage(`[]`),
		Source: "import", Actor: "kazw", Comment: "first", SHA256: "abc",
	}
	if _, err := s.AppendPolicyRevision(ctx, 1, rev); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("wrong expected: %v", err)
	}
	first, err := s.AppendPolicyRevision(ctx, 0, rev)
	if err != nil || first.Revision != 1 || first.CreatedAt.IsZero() {
		t.Fatalf("append: %+v %v", first, err)
	}

	// Exactly one of several writers on the same base revision wins.
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.AppendPolicyRevision(ctx, 1, rev)
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, domain.ErrInvalidState) {
			t.Errorf("concurrent append: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("winners = %d, want 1", won)
	}

	got, err := s.GetPolicyRevision(ctx, 1)
	if err != nil || got.Actor != "kazw" || got.Comment != "first" || got.SHA256 != "abc" || string(got.GroupsJSON) != `{"admin":["a"]}` {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.GetPolicyRevision(ctx, 9); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}
	all, err := s.ListPolicyRevisions(ctx, 0, 0)
	if err != nil || len(all) != 2 || all[0].Revision != 2 {
		t.Fatalf("list: %d %v", len(all), err)
	}
	page, err := s.ListPolicyRevisions(ctx, 1, 1)
	if err != nil || len(page) != 1 || page[0].Revision != 1 {
		t.Fatalf("page: %d %v", len(page), err)
	}
}
