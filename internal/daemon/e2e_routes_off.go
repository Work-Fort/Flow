// SPDX-License-Identifier: Apache-2.0

//go:build !e2e

package daemon

import (
	"net/http"

	"github.com/Work-Fort/Flow/internal/workflow"
)

// registerE2ERoutes does nothing outside e2e builds.
func registerE2ERoutes(*http.ServeMux, *workflow.Service) {}
