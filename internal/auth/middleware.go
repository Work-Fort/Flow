// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// MiddlewareOptions configures authentication dispatch for an HTTP listener.
type MiddlewareOptions struct {
	MTLSOnly      bool
	MTLSSANSuffix string
	JWTValidator  Validator
	KeyValidator  Validator
}

// NewMiddleware creates HTTP authentication middleware with strict scheme
// dispatch. When MTLSOnly is true, every request must carry a verified client
// certificate, and ends with that certificate at the latest. Otherwise, every request must carry Authorization: Bearer
// <token>; `flk_` tokens dispatch only to KeyValidator, and all other Bearer
// tokens dispatch only to JWTValidator.
func NewMiddleware(opts MiddlewareOptions) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if opts.MTLSOnly {
				id, err := ExtractMTLSIdentity(r.TLS, opts.MTLSSANSuffix)
				if err != nil {
					writeAuthError(w, http.StatusUnauthorized, err.Error())
					return
				}
				ctx := ContextWithIdentity(r.Context(), id)
				// The handshake checked the certificate, but a connection and a
				// stream can outlive it.
				if end := r.TLS.VerifiedChains[0][0].NotAfter; !end.IsZero() {
					if !time.Now().Before(end) {
						writeAuthError(w, http.StatusUnauthorized, "client certificate expired")
						return
					}
					var cancel context.CancelFunc
					ctx, cancel = context.WithDeadline(ctx, end)
					defer cancel()
				}
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
			if authHeader == "" {
				writeAuthError(w, http.StatusUnauthorized, "missing credentials")
				return
			}
			scheme, token, ok := parseAuthScheme(authHeader)
			token = strings.TrimSpace(token)
			if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
				writeAuthError(w, http.StatusUnauthorized, "bearer token required")
				return
			}

			if IsScopedKey(token) {
				if opts.KeyValidator == nil {
					writeAuthError(w, http.StatusUnauthorized, "scoped key auth disabled")
					return
				}
				id, err := opts.KeyValidator.Validate(r.Context(), token)
				if err != nil {
					writeAuthError(w, http.StatusUnauthorized, "invalid scoped key")
					return
				}
				next.ServeHTTP(w, r.WithContext(ContextWithIdentity(r.Context(), id)))
				return
			}

			if opts.JWTValidator == nil {
				writeAuthError(w, http.StatusUnauthorized, "bearer JWT auth disabled")
				return
			}
			id, err := opts.JWTValidator.Validate(r.Context(), token)
			if errors.Is(err, ErrReservedName) {
				// Not 401: signing in again would not help.
				writeAuthError(w, http.StatusForbidden, err.Error())
				return
			}
			if err != nil {
				writeAuthError(w, http.StatusUnauthorized, "invalid token")
				return
			}
			if !scopeAllows(id.RestrictedScope, r) {
				writeAuthError(w, http.StatusForbidden, "token audience restricted to POST /v1/refs")
				return
			}
			next.ServeHTTP(w, r.WithContext(ContextWithIdentity(r.Context(), id)))
		})
	}
}

// scopeAllows reports whether an identity with the given restricted scope may
// make request r. Unknown scopes are denied.
func scopeAllows(scope string, r *http.Request) bool {
	switch scope {
	case "":
		return true
	case RestrictedScopeRefs:
		return r.Method == http.MethodPost && r.URL.Path == "/v1/refs"
	default:
		return false
	}
}

func parseAuthScheme(h string) (scheme, token string, ok bool) {
	idx := strings.IndexByte(h, ' ')
	if idx <= 0 || idx == len(h)-1 {
		return "", "", false
	}
	return h[:idx], h[idx+1:], true
}

func writeAuthError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]string{"error": msg}
	if status == http.StatusUnauthorized {
		body["code"] = "unauthenticated"
	}
	_ = json.NewEncoder(w).Encode(body)
}
