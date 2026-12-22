// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunExternalEdits runs the ExternalEditStore contract tests.
func RunExternalEdits(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	check := func(want bool, ids ...string) {
		t.Helper()
		if got, err := s.ExternallyEdited(ctx, ids...); err != nil || got != want {
			t.Errorf("ExternallyEdited(%v) = %v, %v, want %v", ids, got, err, want)
		}
	}
	check(false)
	check(false, "wi_1")
	// Marking comes before the item exists, and may repeat.
	for range 2 {
		if err := s.MarkExternalEdit(ctx, "wi_1"); err != nil {
			t.Fatal(err)
		}
	}
	check(true, "wi_1")
	check(true, "wi_2", "wi_1")
	check(false, "wi_2")
}
