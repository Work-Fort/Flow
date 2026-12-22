// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jwt"
)

// JWKSStub serves an in-process OIDC discovery document + JWKS endpoint
// for e2e tests and signs test JWTs matching that issuer and audience.
type JWKSStub struct {
	Addr           string
	srv            *http.Server
	signJWT        func(id, username, displayName string, groups []string) string
	signExpiredJWT func(id, username, displayName string) string
	signClaims     func(claims map[string]any) string
	signAudience   func(id, username, audience string, groups []string) string
}

// SignClaims signs a 1-hour token with exactly the given claims, which override
// the defaults for iss (this stub), iat and exp.
func (s *JWKSStub) SignClaims(claims map[string]any) string {
	return s.signClaims(claims)
}

// Issuer returns the stub's issuer URL.
func (s *JWKSStub) Issuer() string { return "http://" + s.Addr }

// SignJWTForAudience produces a 1-hour OIDC token for the given audience.
func (s *JWKSStub) SignJWTForAudience(id, username, audience string, groups []string) string {
	return s.signAudience(id, username, audience, groups)
}

// SignJWT produces a 1-hour OIDC token signed by the stub's key, audience "flow".
func (s *JWKSStub) SignJWT(id, username, displayName, _ string) string {
	return s.signJWT(id, username, displayName, nil)
}

// SignJWTWithGroups produces a 1-hour OIDC token including the given groups claim.
func (s *JWKSStub) SignJWTWithGroups(id, username, displayName string, groups []string) string {
	return s.signJWT(id, username, displayName, groups)
}

// SignExpiredJWT mints a JWT whose exp claim is 1 hour in the past.
func (s *JWKSStub) SignExpiredJWT(id, username, displayName, _ string) string {
	return s.signExpiredJWT(id, username, displayName)
}

// Stop shuts the stub's HTTP server down.
func (s *JWKSStub) Stop() {
	s.srv.Close()
}

// StartJWKSStub starts the in-process OIDC discovery + JWKS stub.
func StartJWKSStub() *JWKSStub {
	rawKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(fmt.Sprintf("jwks_stub: generate RSA key: %v", err))
	}

	privJWK, err := jwk.FromRaw(rawKey)
	if err != nil {
		panic(fmt.Sprintf("jwks_stub: create JWK from private key: %v", err))
	}
	_ = privJWK.Set(jwk.KeyIDKey, "test-key-1")
	_ = privJWK.Set(jwk.AlgorithmKey, jwa.RS256)

	privSet := jwk.NewSet()
	_ = privSet.AddKey(privJWK)

	pubSet, err := jwk.PublicSetOf(privSet)
	if err != nil {
		panic(fmt.Sprintf("jwks_stub: derive public key set: %v", err))
	}

	jwksBytes, err := json.Marshal(pubSet)
	if err != nil {
		panic(fmt.Sprintf("jwks_stub: marshal JWKS: %v", err))
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(fmt.Sprintf("jwks_stub: listen: %v", err))
	}
	addr := ln.Addr().String()
	issuer := "http://" + addr

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":   issuer,
			"jwks_uri": issuer + "/jwks",
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksBytes)
	})

	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)

	stub := &JWKSStub{Addr: addr, srv: srv}
	sign := func(id, username, displayName, audience string, groups []string) string {
		now := time.Now()
		b := jwt.NewBuilder().
			Subject(id).
			Issuer(issuer).
			Audience([]string{audience}).
			IssuedAt(now).
			Expiration(now.Add(1*time.Hour)).
			Claim("preferred_username", username).
			Claim("name", displayName)
		if len(groups) > 0 {
			b = b.Claim("groups", groups)
		}
		tok, err := b.Build()
		if err != nil {
			panic(fmt.Sprintf("jwks_stub: build JWT: %v", err))
		}
		signedBytes, err := jwt.Sign(tok, jwt.WithKey(jwa.RS256, privJWK))
		if err != nil {
			panic(fmt.Sprintf("jwks_stub: sign JWT: %v", err))
		}
		return string(signedBytes)
	}

	stub.signJWT = func(id, username, displayName string, groups []string) string {
		return sign(id, username, displayName, "flow", groups)
	}
	stub.signAudience = func(id, username, audience string, groups []string) string {
		return sign(id, username, username, audience, groups)
	}

	stub.signClaims = func(claims map[string]any) string {
		now := time.Now()
		tok, err := jwt.NewBuilder().Issuer(issuer).IssuedAt(now).Expiration(now.Add(time.Hour)).Build()
		if err != nil {
			panic(fmt.Sprintf("jwks_stub: build JWT: %v", err))
		}
		for k, v := range claims {
			if err := tok.Set(k, v); err != nil {
				panic(fmt.Sprintf("jwks_stub: set claim %s: %v", k, err))
			}
		}
		signed, err := jwt.Sign(tok, jwt.WithKey(jwa.RS256, privJWK))
		if err != nil {
			panic(fmt.Sprintf("jwks_stub: sign JWT: %v", err))
		}
		return string(signed)
	}

	stub.signExpiredJWT = func(id, username, displayName string) string {
		past := time.Now().Add(-2 * time.Hour)
		tok, err := jwt.NewBuilder().
			Subject(id).
			Issuer(issuer).
			Audience([]string{"flow"}).
			IssuedAt(past).
			Expiration(past.Add(1*time.Hour)).
			Claim("preferred_username", username).
			Claim("name", displayName).
			Build()
		if err != nil {
			panic(fmt.Sprintf("jwks_stub: build expired JWT: %v", err))
		}
		signedBytes, err := jwt.Sign(tok, jwt.WithKey(jwa.RS256, privJWK))
		if err != nil {
			panic(fmt.Sprintf("jwks_stub: sign expired JWT: %v", err))
		}
		return string(signedBytes)
	}

	return stub
}
