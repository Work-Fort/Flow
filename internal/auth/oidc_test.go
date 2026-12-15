// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func startTestOIDCServer(t *testing.T) (*httptest.Server, *rsa.PrivateKey, string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	const kid = "test-kid-1"
	pubJWK := jose.JSONWebKey{
		Key:       &priv.PublicKey,
		KeyID:     kid,
		Algorithm: string(jose.RS256),
		Use:       "sig",
	}
	jwksBytes, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{pubJWK}})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}

	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":   srv.URL,
			"jwks_uri": srv.URL + "/jwks",
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksBytes)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, priv, kid
}

func signTestJWT(t *testing.T, priv *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: priv}, (&jose.SignerOptions{}).WithHeader("kid", kid))
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatalf("serialize jwt: %v", err)
	}
	return raw
}

func TestOIDCProvider_ValidateAndDiskCache(t *testing.T) {
	srv, priv, kid := startTestOIDCServer(t)
	cacheFile := filepath.Join(t.TempDir(), "oidc-cache.json")

	ctx := context.Background()
	prov, err := NewOIDCProvider(ctx, OIDCConfig{
		Issuer:    srv.URL,
		ClientID:  "flow",
		Audiences: []string{"scope"},
		CacheFile: cacheFile,
	})
	if err != nil {
		t.Fatalf("NewOIDCProvider: %v", err)
	}
	defer prov.Close()

	now := time.Now()
	tok := signTestJWT(t, priv, kid, map[string]any{
		"iss":                srv.URL,
		"sub":                "sub-uuid-123",
		"aud":                []string{"flow"},
		"iat":                now.Unix(),
		"exp":                now.Add(time.Hour).Unix(),
		"preferred_username": "alice",
		"name":               "Alice Example",
		"groups":             []string{"admin", "human"},
	})

	id, err := prov.Validate(ctx, tok)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if id.Subject != "sub-uuid-123" {
		t.Errorf("Subject = %q, want sub-uuid-123", id.Subject)
	}
	if id.Username != "alice" {
		t.Errorf("Username = %q, want alice", id.Username)
	}
	if id.CanonicalName() != "alice" {
		t.Errorf("CanonicalName = %q, want alice", id.CanonicalName())
	}
	if !slices.Equal(id.Groups, []string{"admin", "human"}) {
		t.Errorf("Groups = %v, want [admin human]", id.Groups)
	}

	// Sub fallback when preferred_username is absent.
	tokNoPref := signTestJWT(t, priv, kid, map[string]any{
		"iss": srv.URL,
		"sub": "sub-only-user",
		"aud": "scope",
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	})
	id2, err := prov.Validate(ctx, tokNoPref)
	if err != nil {
		t.Fatalf("Validate no-pref: %v", err)
	}
	if id2.CanonicalName() != "sub-only-user" {
		t.Errorf("CanonicalName = %q, want sub-only-user", id2.CanonicalName())
	}

	// Expired token must fail.
	expired := signTestJWT(t, priv, kid, map[string]any{
		"iss": srv.URL,
		"sub": "sub-uuid-123",
		"aud": "flow",
		"iat": now.Add(-2 * time.Hour).Unix(),
		"exp": now.Add(-time.Hour).Unix(),
	})
	if _, err := prov.Validate(ctx, expired); err == nil {
		t.Fatal("expected expired token error, got nil")
	}

	// Wrong audience must fail.
	wrongAud := signTestJWT(t, priv, kid, map[string]any{
		"iss": srv.URL,
		"sub": "sub-uuid-123",
		"aud": "other-client",
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	})
	if _, err := prov.Validate(ctx, wrongAud); err == nil {
		t.Fatal("expected wrong audience error, got nil")
	}

	// Shut down IdP and verify a new provider starts and validates via disk cache.
	issuerURL := srv.URL
	srv.Close()

	cachedProv, err := NewOIDCProvider(ctx, OIDCConfig{
		Issuer:    issuerURL,
		ClientID:  "flow",
		CacheFile: cacheFile,
	})
	if err != nil {
		t.Fatalf("NewOIDCProvider from disk cache: %v", err)
	}
	defer cachedProv.Close()

	if _, err := cachedProv.Validate(ctx, tok); err != nil {
		t.Fatalf("Validate from disk cache failed: %v", err)
	}
}

func TestOIDCProvider_RefsAudiences(t *testing.T) {
	srv, priv, kid := startTestOIDCServer(t)
	ctx := context.Background()
	now := time.Now()
	sign := func(aud ...string) string {
		return signTestJWT(t, priv, kid, map[string]any{
			"iss": srv.URL, "sub": "u1", "aud": aud,
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		})
	}

	tests := []struct {
		name      string
		cfg       OIDCConfig
		audiences []string
		wantScope string
		wantErr   bool
	}{
		{"full", OIDCConfig{ClientID: "flow", RefsAudiences: []string{"chat"}}, []string{"flow"}, "", false},
		{"refs only", OIDCConfig{ClientID: "flow", RefsAudiences: []string{" chat "}}, []string{"chat"}, RestrictedScopeRefs, false},
		{"full wins over refs", OIDCConfig{ClientID: "flow", RefsAudiences: []string{"chat"}}, []string{"chat", "flow"}, "", false},
		{"unknown", OIDCConfig{ClientID: "flow", RefsAudiences: []string{"chat"}}, []string{"other"}, "", true},
		{"no full set still restricts", OIDCConfig{RefsAudiences: []string{"chat"}}, []string{"chat"}, RestrictedScopeRefs, false},
		{"no full set accepts others", OIDCConfig{RefsAudiences: []string{"chat"}}, []string{"other"}, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.Issuer = srv.URL
			prov, err := NewOIDCProvider(ctx, cfg)
			if err != nil {
				t.Fatalf("NewOIDCProvider: %v", err)
			}
			defer prov.Close()
			id, err := prov.Validate(ctx, sign(tc.audiences...))
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate err = %v, wantErr %v", err, tc.wantErr)
			}
			if id.RestrictedScope != tc.wantScope {
				t.Fatalf("RestrictedScope = %q, want %q", id.RestrictedScope, tc.wantScope)
			}
		})
	}
}

func TestOIDCProvider_RejectsOverlappingAudiences(t *testing.T) {
	for name, cfg := range map[string]OIDCConfig{
		"client id": {ClientID: "flow", RefsAudiences: []string{"flow"}},
		"audiences": {ClientID: "flow", Audiences: []string{"chat"}, RefsAudiences: []string{"chat"}},
	} {
		cfg.Issuer = "http://127.0.0.1:1"
		if prov, err := NewOIDCProvider(context.Background(), cfg); err == nil {
			prov.Close()
			t.Fatalf("%s: expected overlap error", name)
		}
	}
}

func TestOIDCProvider_ExplicitJWKSURL(t *testing.T) {
	const issuer = "http://127.0.0.1:16180"
	backend, priv, kid := startTestOIDCServer(t)

	// Front the test IdP so every request path is recorded.
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		backend.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	ctx := context.Background()
	now := time.Now()
	sign := func(iss, aud string) string {
		return signTestJWT(t, priv, kid, map[string]any{
			"iss": iss, "sub": "u1", "aud": aud,
			"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		})
	}

	cfg := OIDCConfig{
		Issuer:    issuer,
		JWKSURL:   " " + srv.URL + "/jwks ",
		Audiences: []string{"workfort-local"},
		CacheFile: filepath.Join(t.TempDir(), "oidc-cache.json"),
	}
	check := func(t *testing.T, prov *OIDCProvider) {
		t.Helper()
		if _, err := prov.Validate(ctx, sign(issuer, "workfort-local")); err != nil {
			t.Errorf("valid token rejected: %v", err)
		}
		if _, err := prov.Validate(ctx, sign(srv.URL, "workfort-local")); err == nil {
			t.Error("token with wrong iss accepted")
		}
		if _, err := prov.Validate(ctx, sign(issuer, "other")); err == nil {
			t.Error("token with wrong aud accepted")
		}
	}

	prov, err := NewOIDCProvider(ctx, cfg)
	if err != nil {
		t.Fatalf("NewOIDCProvider: %v", err)
	}
	defer prov.Close()
	check(t, prov)

	// Only the JWKS is fetched: a discovery attempt would hit the issuer and
	// fail, or show up here if it were aimed at the JWKS host.
	mu.Lock()
	got := slices.Clone(paths)
	mu.Unlock()
	if !slices.Equal(got, []string{"/jwks"}) {
		t.Errorf("requested paths = %v, want [/jwks]", got)
	}

	// With the JWKS host down, a new provider validates from the disk cache.
	srv.Close()
	cached, err := NewOIDCProvider(ctx, cfg)
	if err != nil {
		t.Fatalf("NewOIDCProvider from disk cache: %v", err)
	}
	defer cached.Close()
	if want := (DiscoveryDoc{Issuer: issuer, JWKSURI: srv.URL + "/jwks"}); cached.discovery == nil || *cached.discovery != want {
		t.Errorf("cached discovery = %+v, want %+v", cached.discovery, want)
	}
	check(t, cached)
}
