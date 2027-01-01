// SPDX-License-Identifier: Apache-2.0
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
			r.URL.Path == "/healthz",
			r.URL.Path == "/readyz",
			r.URL.Path == "/v1/webhooks/github",
			r.URL.Path == "/v1/webhooks/nexus",
			// Signed media: the URL's HMAC signature is the capability.
			strings.HasPrefix(r.URL.Path, "/media/") && (r.Method == http.MethodGet || r.Method == http.MethodHead),
			strings.HasPrefix(r.URL.Path, "/ui/"),
			r.URL.Path == "/openapi",
			strings.HasPrefix(r.URL.Path, "/docs"):
			unprotected.ServeHTTP(w, r)
		default:
			protected.ServeHTTP(w, r)
		}
	})
}
