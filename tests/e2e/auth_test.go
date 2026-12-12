// SPDX-License-Identifier: GPL-2.0-only
package e2e_test

import (
	"net/http"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func TestAuth_BearerJWTHappyPath(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	tok := env.Daemon.SignJWT("usr-001", "alice", "Alice Tester", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), tok)

	status, body, err := c.GetJSON("/v1/templates", nil)
	if err != nil {
		t.Fatalf("get /v1/templates: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("status=%d body=%s", status, body)
	}
}

func TestAuth_NoAuthHeaderReturns401(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	c := harness.NewClientNoAuth(env.Daemon.BaseURL())
	status, body, err := c.GetJSON("/v1/templates", nil)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s, want 401", status, body)
	}
}

func TestAuth_MalformedAuthorizationReturns401(t *testing.T) {
	cases := []struct {
		name, raw string
	}{
		{"empty value", ""},
		{"no scheme", "garbage-without-space"},
		{"unknown scheme", "Basic dXNlcjpwYXNz"},
		{"legacy api-key scheme", "ApiKey-v1 secret"},
		{"bearer no token", "Bearer"},
		{"bearer empty token", "Bearer "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := harness.NewEnv(t)
			defer env.Cleanup(t)

			c := harness.NewClientRawAuth(env.Daemon.BaseURL(), tc.raw)
			status, body, err := c.GetJSON("/v1/templates", nil)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if status != http.StatusUnauthorized {
				t.Fatalf("status=%d body=%s, want 401", status, body)
			}
		})
	}
}

func TestAuth_ExpiredJWTReturns401(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	expired := env.JWKS.SignExpiredJWT("usr-002", "expired-user", "Expired", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), expired)

	status, body, err := c.GetJSON("/v1/templates", nil)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s, want 401", status, body)
	}
}

func TestAuth_ApiKeyV1SchemeRejected(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	jwtTok := env.Daemon.SignJWT("usr-003", "user-with-jwt", "User", "user")
	c := harness.NewClientAPIKey(env.Daemon.BaseURL(), jwtTok)

	status, body, err := c.GetJSON("/v1/templates", nil)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s, want 401", status, body)
	}
}

func TestAuth_PublicHealthSkipsAuth(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	c := harness.NewClientNoAuth(env.Daemon.BaseURL())

	if status, body, err := c.GetJSON("/v1/health", nil); err != nil {
		t.Fatalf("/v1/health: %v", err)
	} else if status != http.StatusOK {
		t.Errorf("/v1/health status=%d body=%s, want 200", status, body)
	}

	if status, body, err := c.GetJSON("/ui/health", nil); err != nil {
		t.Fatalf("/ui/health: %v", err)
	} else if status == http.StatusUnauthorized || status == http.StatusForbidden {
		t.Errorf("/ui/health status=%d body=%s, want not 401/403", status, body)
	}
}
