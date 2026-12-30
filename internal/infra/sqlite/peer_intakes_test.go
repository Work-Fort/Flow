// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestPeerIntakes(t *testing.T) { storetest.RunPeerIntakes(t, openTestStore) }
