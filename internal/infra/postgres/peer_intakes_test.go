// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestPeerIntakes(t *testing.T) { storetest.RunPeerIntakes(t, openTestStore) }
