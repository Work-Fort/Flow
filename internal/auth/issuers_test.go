// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func testerNamespace() *Namespace {
	return &Namespace{SubjectPrefix: "tester:", UsernamePrefix: "t-", GroupsPrefix: "tester:"}
}

func newTestProvider(t *testing.T, cfg OIDCConfig) *OIDCProvider {
	t.Helper()
	p, err := NewOIDCProvider(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestMultiIssuer(t *testing.T) {
	mainSrv, mainKey, kid := startTestOIDCServer(t)
	testSrv, testKey, _ := startTestOIDCServer(t) // the same key ID, another key
	m, err := NewMultiIssuer(
		newTestProvider(t, OIDCConfig{Issuer: mainSrv.URL, ClientID: "flow", AgentClaim: "type"}),
		newTestProvider(t, OIDCConfig{Issuer: testSrv.URL, ClientID: "flow-testers", AgentClaim: "type", Namespace: testerNamespace()}),
	)
	if err != nil {
		t.Fatal(err)
	}
	claims := func(iss, aud string) map[string]any {
		return map[string]any{
			"iss": iss, "aud": aud, "sub": "s1", "exp": time.Now().Add(time.Hour).Unix(),
			"preferred_username": "kazw", "type": "agent", "groups": []string{"admin"},
		}
	}
	id, err := m.Validate(context.Background(), signTestJWT(t, mainKey, kid, claims(mainSrv.URL, "flow")))
	if err != nil || id.Subject != "s1" || id.Username != "kazw" || !slices.Equal(id.Groups, []string{"admin"}) || id.External || !id.Agent {
		t.Errorf("main issuer: %+v, %v", id, err)
	}
	id, err = m.Validate(context.Background(), signTestJWT(t, testKey, kid, claims(testSrv.URL, "flow-testers")))
	if err != nil || id.Subject != "tester:s1" || id.Username != "t-kazw" || !slices.Equal(id.Groups, []string{"tester:admin"}) || !id.External || id.Agent {
		t.Errorf("additional issuer: %+v, %v", id, err)
	}

	for name, tok := range map[string]string{
		"unknown issuer":           signTestJWT(t, testKey, kid, claims("https://elsewhere.example", "flow")),
		"issuer differs by slash":  signTestJWT(t, testKey, kid, claims(testSrv.URL+"/", "flow-testers")),
		"tester key, main issuer":  signTestJWT(t, testKey, kid, claims(mainSrv.URL, "flow")),
		"main key, tester issuer":  signTestJWT(t, mainKey, kid, claims(testSrv.URL, "flow-testers")),
		"the main issuer's client": signTestJWT(t, testKey, kid, claims(testSrv.URL, "flow")),
		"not a jwt":                "abc",
	} {
		if id, err := m.Validate(context.Background(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: %+v, %v, want ErrInvalidToken", name, id, err)
		}
	}
}

func TestNewMultiIssuer_RejectsAmbiguity(t *testing.T) {
	provider := func(iss string, ns *Namespace) *OIDCProvider {
		return &OIDCProvider{cfg: OIDCConfig{Issuer: iss, Namespace: ns}}
	}
	ns := func(s, u, g string) *Namespace { return &Namespace{s, u, g} }
	main := provider("a", nil)
	for name, ps := range map[string][]*OIDCProvider{
		"same issuer":        {main, provider("a", testerNamespace())},
		"two main issuers":   {main, provider("b", nil)},
		"same prefixes":      {main, provider("b", testerNamespace()), provider("c", testerNamespace())},
		"overlapping prefix": {main, provider("b", testerNamespace()), provider("c", ns("guest:", "T-x-", "guest:"))},
	} {
		if _, err := NewMultiIssuer(ps...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := NewMultiIssuer(main, provider("b", testerNamespace()), provider("c", ns("guest:", "g-", "guest:"))); err != nil {
		t.Errorf("distinct issuers: %v", err)
	}
	for _, bad := range []*Namespace{ns("", "t-", "x:"), ns("x:", "", "x:"), ns("x:", "t-", ""), ns("x*", "t-", "x:")} {
		if _, err := NewOIDCProvider(context.Background(), OIDCConfig{Issuer: "http://127.0.0.1:1", Namespace: bad}); err == nil {
			t.Errorf("prefixes %+v accepted", bad)
		}
	}
}

func TestMiddleware_ReservedName(t *testing.T) {
	h := NewMiddleware(MiddlewareOptions{JWTValidator: &stubValidator{err: ErrReservedName}})(http.NotFoundHandler())
	req := httptest.NewRequest(http.MethodGet, "/v1/projects", nil)
	req.Header.Set("Authorization", "Bearer a.b.c")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("status %d, want 403", rec.Code)
	}
}

// The issuer of agents in delegated calls is never the issuer of a token.
func TestAgentIssuerIsNoTokenIssuer(t *testing.T) {
	for _, iss := range []string{AgentIssuer, AgentIssuer + "/", "URN:workfort:hive:agents"} {
		for _, ns := range []*Namespace{nil, testerNamespace()} {
			if p, err := NewOIDCProvider(t.Context(), OIDCConfig{Issuer: iss, JWKSURL: "http://127.0.0.1:1", Namespace: ns}); err == nil {
				p.Close()
				t.Errorf("%s is accepted as an issuer", iss)
			}
		}
	}
	srv, key, kid := startTestOIDCServer(t)
	p := newTestProvider(t, OIDCConfig{Issuer: srv.URL, ClientID: "flow"})
	m, err := NewMultiIssuer(p)
	if err != nil {
		t.Fatal(err)
	}
	tok := signTestJWT(t, key, kid, map[string]any{"iss": AgentIssuer, "aud": "flow", "sub": "lead-1", "exp": time.Now().Add(time.Hour).Unix()})
	for name, v := range map[string]Validator{"one issuer": p, "several": m} {
		if id, err := v.Validate(t.Context(), tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: %+v, %v", name, id, err)
		}
	}
}
