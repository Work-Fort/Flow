// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestAgentKeys(t *testing.T) {
	storetest.RunAgentKeys(t, func(t *testing.T) domain.Store {
		s, err := Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}
