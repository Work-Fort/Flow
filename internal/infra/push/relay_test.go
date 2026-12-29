// SPDX-License-Identifier: Apache-2.0
package push

import (
	"context"
	"crypto"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// dpopFixture is contract-tests/dpop_ed25519.json of Work-Fort/Proto, which the
// relay is tested with too.
type dpopFixture struct {
	Keys []struct {
		ID      string `json:"id"`
		Private struct {
			D string `json:"d"`
		} `json:"private_key_jwk"`
		JKT string `json:"jkt"`
	} `json:"keys"`
	Registration struct {
		WakeToken string `json:"wake_token"`
		BoundKey  string `json:"bound_key"`
	} `json:"registration"`
	Relay struct {
		Method string `json:"method"`
		URL    string `json:"url"`
		MaxAge int64  `json:"max_age_seconds"`
		Skew   int64  `json:"max_future_skew_seconds"`
	} `json:"relay"`
	Cases []struct {
		ID    string `json:"id"`
		Steps []struct {
			Now           int64  `json:"now"`
			Authorization string `json:"authorization"`
			ProofHeader   string `json:"proof_header"`
			ProofPayload  string `json:"proof_payload"`
			DPoP          string `json:"dpop"`
			Expect        struct {
				Status int `json:"http_status"`
			} `json:"expect"`
		} `json:"steps"`
	} `json:"cases"`
}

func loadFixture(t *testing.T) (f dpopFixture, keys map[string]domain.PushSenderKey) {
	t.Helper()
	raw, err := os.ReadFile("testdata/dpop_ed25519.json")
	if err == nil {
		err = json.Unmarshal(raw, &f)
	}
	if err != nil {
		t.Fatal(err)
	}
	keys = map[string]domain.PushSenderKey{}
	for _, k := range f.Keys {
		keys[k.ID] = domain.PushSenderKey{ID: k.JKT, Seed: domain.Secret(k.Private.D)}
	}
	return f, keys
}

// verifier checks proofs as the relay does.
type verifier struct {
	f    dpopFixture
	jkt  string
	url  string
	seen map[string]bool
}

func (v *verifier) check(authorization, proof string, now int64) error {
	token, ok := strings.CutPrefix(authorization, "DPoP ")
	if !ok || token != v.f.Registration.WakeToken {
		return errors.New("authorization")
	}
	tok, err := jwt.ParseSigned(proof, []jose.SignatureAlgorithm{jose.EdDSA})
	if err != nil {
		return err
	}
	h := tok.Headers[0]
	if h.ExtraHeaders[jose.HeaderType] != "dpop+jwt" || h.JSONWebKey == nil || !h.JSONWebKey.IsPublic() {
		return errors.New("header")
	}
	jkt, err := h.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil || base64.RawURLEncoding.EncodeToString(jkt) != v.jkt {
		return errors.New("another key")
	}
	var c proofClaims
	if err := tok.Claims(h.JSONWebKey, &c); err != nil {
		return err
	}
	ath := sha256.Sum256([]byte(token))
	switch {
	case c.JTI == "" || v.seen[c.JTI]:
		return errors.New("jti")
	case c.HTM != v.f.Relay.Method, c.HTU != v.url:
		return errors.New("htm or htu")
	case c.ATH != base64.RawURLEncoding.EncodeToString(ath[:]):
		return errors.New("ath")
	case c.IAT == nil, int64(*c.IAT) < now-v.f.Relay.MaxAge, int64(*c.IAT) > now+v.f.Relay.Skew:
		return errors.New("iat")
	}
	v.seen[c.JTI] = true
	return nil
}

// The verifier that the tests below use agrees with every case of the fixture.
func TestFixtureCases(t *testing.T) {
	f, keys := loadFixture(t)
	if len(f.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range f.Cases {
		t.Run(c.ID, func(t *testing.T) {
			v := &verifier{f: f, jkt: keys[f.Registration.BoundKey].ID, url: f.Relay.URL, seen: map[string]bool{}}
			for i, s := range c.Steps {
				if err := v.check(s.Authorization, s.DPoP, s.Now); (err == nil) != (s.Expect.Status < 300) {
					t.Fatalf("step %d: want status %d, got %v", i, s.Expect.Status, err)
				}
			}
		})
	}
}

// Our proof of the fixture's request is the fixture's, but for jti and the
// order of the members.
func TestProofMatchesFixture(t *testing.T) {
	f, keys := loadFixture(t)
	step := f.Cases[0].Steps[0]
	key := keys[f.Registration.BoundKey]
	proof, err := newProof(key, f.Relay.Method, f.Relay.URL, f.Registration.WakeToken, time.Unix(step.Now, 0))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d parts", len(parts))
	}
	for i, want := range []string{step.ProofHeader, step.ProofPayload} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		var g, w map[string]any
		if json.Unmarshal(raw, &g) != nil || json.Unmarshal([]byte(want), &w) != nil {
			t.Fatalf("not JSON: %s", raw)
		}
		if i == 1 && (g["jti"] == "" || g["jti"] == nil) {
			t.Fatal("no jti")
		}
		delete(g, "jti")
		delete(w, "jti")
		if !reflect.DeepEqual(g, w) {
			t.Errorf("part %d = %v, want %v", i, g, w)
		}
	}
	v := &verifier{f: f, jkt: key.ID, url: f.Relay.URL, seen: map[string]bool{}}
	if err := v.check("DPoP "+f.Registration.WakeToken, proof, step.Now); err != nil {
		t.Fatal(err)
	}
}

// The key ID that clients bind is the RFC 7638 thumbprint.
func TestSenderKeyThumbprint(t *testing.T) {
	key, err := domain.NewPushSenderKey()
	if err != nil {
		t.Fatal(err)
	}
	private, err := key.Private()
	if err != nil {
		t.Fatal(err)
	}
	want, err := (&jose.JSONWebKey{Key: private.Public()}).Thumbprint(crypto.SHA256)
	if err != nil || base64.RawURLEncoding.EncodeToString(want) != key.ID {
		t.Fatalf("key ID %q, want %x (%v)", key.ID, want, err)
	}
}

type gotRequest struct {
	*http.Request
	body string
}

func TestRelayWake(t *testing.T) {
	f, keys := loadFixture(t)
	key := keys["fort"]
	v := &verifier{f: f, jkt: key.ID, seen: map[string]bool{}}
	var got []gotRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, gotRequest{r, string(b)})
		if err := v.check(r.Header.Get("Authorization"), r.Header.Get("DPoP"), time.Now().Unix()); err != nil {
			t.Errorf("proof refused: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	v.url = srv.URL + "/v1/wake"
	relay, err := NewRelay(srv.URL+"/", func(context.Context) (domain.PushSenderKey, error) { return key, nil })
	if err != nil || relay.Origin() != srv.URL {
		t.Fatalf("relay %v, %v", relay, err)
	}
	reg := domain.PushRegistration{
		Owner: domain.PushOwner{Subject: "secret-subject", Username: "secret-name"}, ID: "reg-secret-route", Generation: 1,
		Transport: domain.PushTransportRelay, Target: domain.Secret(f.Registration.WakeToken), DeviceLabel: "Secret Phone",
	}
	// The second is a retry: the verifier refuses a proof that it had before.
	for range 2 {
		if err := relay.Wake(t.Context(), reg, "wake-1"); err != nil {
			t.Fatal(err)
		}
	}
	// A new key is used at once.
	key = keys["other-fort"]
	v.jkt = key.ID
	if err := relay.Wake(t.Context(), reg, "wake-2"); err != nil {
		t.Fatal(err)
	}
	for i, r := range got {
		if want := []string{"wake-1", "wake-1", "wake-2"}[i]; r.Header.Get("Idempotency-Key") != want {
			t.Errorf("request %d: key %q, want %q", i, r.Header.Get("Idempotency-Key"), want)
		}
		if r.Method+" "+r.URL.String() != "POST /v1/wake" || strings.ReplaceAll(r.body, " ", "") != `{"urgency":"WAKE_URGENCY_HIGH"}` {
			t.Errorf("request %d: %s %s %s", i, r.Method, r.URL, r.body)
		}
		h := maps.Clone(r.Header)
		h.Del("Authorization")
		raw, _ := json.Marshal(h)
		for _, secret := range []string{f.Registration.WakeToken, reg.ID, reg.Owner.Subject, reg.Owner.Username, reg.DeviceLabel, "Bearer"} {
			if strings.Contains(string(raw)+r.body, secret) {
				t.Errorf("request %d has %q", i, secret)
			}
		}
	}
}

func TestRelayAnswers(t *testing.T) {
	_, keys := loadFixture(t)
	var status, hits int
	var header map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	relay, err := NewRelay(srv.URL, func(context.Context) (domain.PushSenderKey, error) { return keys["fort"], nil })
	if err != nil {
		t.Fatal(err)
	}
	special := []error{domain.ErrPushGone, domain.ErrPushGrantRefused, domain.ErrPushRejected}
	check := func(t *testing.T, want error, after time.Duration) {
		t.Helper()
		err := relay.Wake(t.Context(), domain.PushRegistration{ID: "r", Target: "wake-token"}, "k")
		if err == nil || strings.Contains(err.Error(), "wake-token") {
			t.Fatalf("err = %v", err)
		}
		for _, s := range special {
			if errors.Is(err, s) != (want == s) {
				t.Errorf("err = %v, want %v", err, want)
			}
		}
		var later *domain.PushRetryLaterError
		if errors.As(err, &later) != (after > 0) || after > 0 && later.After != after {
			t.Errorf("err = %v, want a wait of %s", err, after)
		}
	}
	for _, c := range []struct {
		name   string
		status int
		header map[string]string
		want   error // nil: temporary
		after  time.Duration
	}{
		{name: "gone", status: 410, want: domain.ErrPushGone},
		{name: "token refused", status: 401, header: map[string]string{"WWW-Authenticate": `DPoP realm="x", error="invalid_token"`}, want: domain.ErrPushGrantRefused},
		{name: "proof refused", status: 401, header: map[string]string{"WWW-Authenticate": `DPoP error="invalid_dpop_proof", error_description="not error=\"invalid_token\""`}},
		{name: "another scheme", status: 401, header: map[string]string{"WWW-Authenticate": `Bearer error="invalid_token"`}},
		{name: "no challenge", status: 401},
		{name: "not found", status: 404, want: domain.ErrPushRejected},
		{name: "bad request", status: 400, want: domain.ErrPushRejected},
		{name: "redirect", status: 307, header: map[string]string{"Location": srv.URL + "/elsewhere"}, want: domain.ErrPushRejected},
		{name: "rate limited", status: 429, header: map[string]string{"Retry-After": "30"}, after: 30 * time.Second},
		{name: "rate limited for ages", status: 429, header: map[string]string{"Retry-After": "99999999999"}, after: maxRetryAfter},
		{name: "rate limited, no time", status: 429},
		{name: "server error", status: 500},
		{name: "unavailable", status: 503, header: map[string]string{"Retry-After": "5"}, after: 5 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, header, hits = c.status, c.header, 0
			check(t, c.want, c.after)
			if hits != 1 {
				t.Errorf("%d requests", hits)
			}
		})
	}
	srv.Close()
	check(t, nil, 0)
}

func TestRelayOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://push.example.com":       "https://push.example.com",
		"https://Push.Example.com:8443/": "https://push.example.com:8443",
		"http://127.0.0.1:8787":          "http://127.0.0.1:8787",
		"http://localhost:8787":          "http://localhost:8787",
		"http://push.example.com":        "",
		"https://push.example.com/base":  "",
		"https://u:p@push.example.com":   "",
		"https://push.example.com?a=b":   "",
		"push.example.com":               "",
		"":                               "",
	} {
		r, err := NewRelay(raw, nil)
		if (err == nil) != (want != "") || err == nil && r.Origin() != want {
			t.Errorf("%q: %v, %v", raw, r, err)
		}
	}
}
