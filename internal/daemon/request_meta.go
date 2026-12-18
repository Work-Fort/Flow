// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"
)

type requestMetaKey struct{}

// requestMeta is caller metadata from the HTTP request, kept in the request
// context for handlers that log who called them.
type requestMeta struct {
	RemoteAddr string
	UserAgent  string
}

// withRequestMeta stores the request's remote address and user agent in its
// context. It logs nothing itself.
func withRequestMeta(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), requestMetaKey{}, requestMeta{
			RemoteAddr: r.RemoteAddr,
			UserAgent:  r.UserAgent(),
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requestMetaFromContext returns the metadata withRequestMeta stored, or the
// zero value.
func requestMetaFromContext(ctx context.Context) requestMeta {
	m, _ := ctx.Value(requestMetaKey{}).(requestMeta)
	return m
}
