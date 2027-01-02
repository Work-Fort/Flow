// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestTemplateAdvisories(t *testing.T) { storetest.RunTemplateAdvisories(t, openTestStore) }
