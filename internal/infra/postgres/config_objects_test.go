// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestConfigObjects(t *testing.T) { storetest.RunConfigObjects(t, openTestStore) }

func TestProtected(t *testing.T) { storetest.RunProtected(t, openTestStore) }

func TestMaxWIP(t *testing.T) { storetest.RunMaxWIP(t, openTestStore) }
