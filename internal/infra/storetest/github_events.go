// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunGitHubEventCursors runs the GitHubEventCursorStore contract tests.
func RunGitHubEventCursors(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.GetGitHubEventCursor(ctx, "ins_1", "flow"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing cursor: err = %v, want ErrNotFound", err)
	}
	base := time.Date(2026, 12, 15, 12, 0, 0, 123456000, time.UTC)
	for _, want := range []domain.GitHubEventCursor{
		{InstanceID: "ins_1", Repo: "flow", After: 3},
		{InstanceID: "ins_1", Repo: "flow", FeedID: "f1", After: 1 << 40, Primed: true, BaselineAt: base},
		{InstanceID: "ins_1", Repo: "hive", After: 7},
		{InstanceID: "ins_2", Repo: "flow", After: 9},
	} {
		if err := s.PutGitHubEventCursor(ctx, &want); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetGitHubEventCursor(ctx, want.InstanceID, want.Repo)
		if err != nil {
			t.Fatal(err)
		}
		if *got != want {
			t.Fatalf("cursor = %+v, want %+v", *got, want)
		}
	}
	// Cursors of other repos and instances are independent.
	got, err := s.GetGitHubEventCursor(ctx, "ins_1", "flow")
	if err != nil || got.After != 1<<40 || !got.Primed {
		t.Fatalf("cursor = %+v, %v", got, err)
	}
}
