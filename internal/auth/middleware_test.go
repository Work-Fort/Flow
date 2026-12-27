// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type stubValidator struct {
	id    Identity
	err   error
	calls int
}

func (s *stubValidator) Validate(_ context.Context, _ string) (Identity, error) {
	s.calls++
	return s.id, s.err
}

func TestMiddleware_StrictDispatch(t *testing.T) {
	jwtV := &stubValidator{id: Identity{Subject: "u1", Username: "alice", AuthMethod: "oidc"}}
	keyV := &stubValidator{id: Identity{Subject: "bot-1", Username: "bot-1", Project: "alpha", AuthMethod: "key"}}

	mw := NewMiddleware(MiddlewareOptions{
		JWTValidator: jwtV,
		KeyValidator: keyV,
	})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := IdentityFromContext(r.Context())
		if !ok {
			t.Fatal("missing identity in context")
		}
		w.Header().Set("X-Caller", id.CanonicalName()+":"+id.AuthMethod)
		w.WriteHeader(http.StatusOK)
	}))

	// 1. OIDC JWT routes only to JWTValidator.
	req := httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	req.Header.Set("Authorization", "Bearer eyJ.jwt.sig")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Caller") != "alice:oidc" {
		t.Fatalf("jwt path failed: code=%d caller=%q", rec.Code, rec.Header().Get("X-Caller"))
	}
	if jwtV.calls != 1 || keyV.calls != 0 {
		t.Fatalf("unexpected validator calls: jwt=%d key=%d", jwtV.calls, keyV.calls)
	}

	// 2. Scoped flk_ key routes only to KeyValidator.
	req2 := httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	req2.Header.Set("Authorization", "Bearer flk_deadbeef")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Caller") != "bot-1:key" {
		t.Fatalf("key path failed: code=%d caller=%q", rec2.Code, rec2.Header().Get("X-Caller"))
	}
	if jwtV.calls != 1 || keyV.calls != 1 {
		t.Fatalf("unexpected validator calls: jwt=%d key=%d", jwtV.calls, keyV.calls)
	}

	// 3. Reject non-Bearer schemes and empty headers.
	for _, hdr := range []string{"", "Basic dXNlcjpwYXNz", "ApiKey-v1 secret", "Bearer", "Bearer "} {
		r := httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
		if hdr != "" {
			r.Header.Set("Authorization", hdr)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("hdr %q: got %d, want 401", hdr, w.Code)
		}
	}

	// 4. Failed JWT never falls through to KeyValidator.
	jwtFail := &stubValidator{err: errors.New("bad sig")}
	mw2 := NewMiddleware(MiddlewareOptions{JWTValidator: jwtFail, KeyValidator: keyV})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	r3 := httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	r3.Header.Set("Authorization", "Bearer not-a-jwt")
	w3 := httptest.NewRecorder()
	mw2.ServeHTTP(w3, r3)
	if w3.Code != http.StatusUnauthorized || keyV.calls != 1 {
		t.Fatalf("cross-fallthrough check failed: code=%d keyCalls=%d", w3.Code, keyV.calls)
	}
}

func TestMiddleware_RefsScope(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	cases := []struct {
		scope, method, path string
		want                int
	}{
		{RestrictedScopeRefs, http.MethodPost, "/v1/refs", http.StatusOK},
		{RestrictedScopeRefs, http.MethodGet, "/v1/refs", http.StatusForbidden},
		{RestrictedScopeRefs, http.MethodPost, "/v1/refs/", http.StatusForbidden},
		{RestrictedScopeRefs, http.MethodGet, "/v1/items", http.StatusForbidden},
		{RestrictedScopeRefs, http.MethodPost, "/v1/instances", http.StatusForbidden},
		{RestrictedScopeRefs, http.MethodPost, "/mcp", http.StatusForbidden},
		{RestrictedScopeRefs, http.MethodPost, "/v1/webhooks/combine", http.StatusForbidden},
		{"unknown", http.MethodPost, "/v1/refs", http.StatusForbidden},
		{"", http.MethodGet, "/v1/items", http.StatusOK},
	}
	for _, tc := range cases {
		v := &stubValidator{id: Identity{Subject: "u1", AuthMethod: "oidc", RestrictedScope: tc.scope}}
		h := NewMiddleware(MiddlewareOptions{JWTValidator: v})(ok)
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer a.b.c")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("scope %q %s %s = %d, want %d", tc.scope, tc.method, tc.path, rec.Code, tc.want)
		}
	}
}

// Vector enroll-expired-certificate-old-session, on Flow's side: a connection
// that outlives its client certificate gets nothing more, and a stream ends.
func TestMiddleware_CertificateExpiresDuringASession(t *testing.T) {
	served := 0
	h := NewMiddleware(MiddlewareOptions{MTLSOnly: true, MTLSSANSuffix: ".agents.example.internal"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served++
		select { // a stream
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
			t.Error("the stream outlived the certificate")
		}
	}))
	leaf := &x509.Certificate{DNSNames: []string{"agt-1.agents.example.internal"}, NotAfter: time.Now().Add(100 * time.Millisecond)}
	req := httptest.NewRequest(http.MethodGet, "/v1/notifications", nil)
	req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}}
	h.ServeHTTP(httptest.NewRecorder(), req)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if served != 1 || rec.Code != http.StatusUnauthorized {
		t.Errorf("served %d, then %d", served, rec.Code)
	}
}
