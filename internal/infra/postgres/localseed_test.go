// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestLocalSeed(t *testing.T) {
	storetest.RunLocalSeed(t, openTestStore)
}

func TestPolicyFileSeed(t *testing.T) { storetest.RunPolicyFileSeed(t, openTestStore) }
