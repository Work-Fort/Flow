// SPDX-License-Identifier: GPL-2.0-only
package daemon

import (
	"net/http"
	"strings"
)

// publicPathSkip routes public paths (health, UI assets, OpenAPI docs) to the
// unprotected handler, and all other paths through the auth middleware.
func publicPathSkip(protected http.Handler, unprotected http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/health",
			strings.HasPrefix(r.URL.Path, "/ui/"),
			r.URL.Path == "/openapi",
			strings.HasPrefix(r.URL.Path, "/docs"):
			unprotected.ServeHTTP(w, r)
		default:
			protected.ServeHTTP(w, r)
		}
	})
}
