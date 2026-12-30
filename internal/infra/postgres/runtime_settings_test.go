// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestRuntimeSettings(t *testing.T) { storetest.RunRuntimeSettings(t, openTestStore) }

func TestNexusOrigins(t *testing.T) { storetest.RunNexusOrigins(t, openTestStore) }
