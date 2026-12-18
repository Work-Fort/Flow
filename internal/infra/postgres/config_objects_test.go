// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestConfigObjects(t *testing.T) { storetest.RunConfigObjects(t, openTestStore) }
