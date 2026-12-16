// SPDX-License-Identifier: Apache-2.0

// Package stdwebhook verifies and signs Standard Webhooks
// (https://www.standardwebhooks.com): a POST whose webhook-signature header
// carries "v1,<base64 HMAC-SHA256>" of "<webhook-id>.<webhook-timestamp>.<body>",
// keyed with the bytes of a whsec_ secret.
package stdwebhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// SecretPrefix starts every Standard Webhooks symmetric secret.
const SecretPrefix = "whsec_"

// DefaultTolerance is how far webhook-timestamp may be from now.
const DefaultTolerance = 5 * time.Minute

// Header names.
const (
	HeaderID        = "webhook-id"
	HeaderTimestamp = "webhook-timestamp"
	HeaderSignature = "webhook-signature"
)

// Errors returned by Verify. ErrMissingHeaders and ErrBadTimestamp are also
// signature failures (ErrSignature) for callers that do not care which.
var (
	ErrSignature      = errors.New("webhook signature does not verify")
	ErrMissingHeaders = fmt.Errorf("%w: webhook-id, webhook-timestamp or webhook-signature missing", ErrSignature)
	ErrBadTimestamp   = fmt.Errorf("%w: webhook-timestamp missing, malformed or outside the tolerance", ErrSignature)
)

// Verifier checks the signature of a delivery. Its zero value is unusable:
// build it with NewVerifier.
type Verifier struct {
	key []byte
	// Tolerance bounds the age (and the future skew) of webhook-timestamp;
	// zero is DefaultTolerance.
	Tolerance time.Duration
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// NewVerifier decodes a whsec_ secret (the prefix may be left out).
func NewVerifier(secret string) (*Verifier, error) {
	raw := strings.TrimPrefix(strings.TrimSpace(secret), SecretPrefix)
	if raw == "" {
		return nil, errors.New("webhook secret is empty")
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, errors.New("webhook secret: not whsec_ followed by standard base64")
	}
	if len(key) < 16 {
		return nil, errors.New("webhook secret: shorter than 16 bytes")
	}
	return &Verifier{key: key}, nil
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Sign returns the webhook-signature value of a delivery ("v1,<base64>").
func (v *Verifier) Sign(id string, ts time.Time, body []byte) string {
	return "v1," + base64.StdEncoding.EncodeToString(v.mac(id, strconv.FormatInt(ts.Unix(), 10), body))
}

func (v *Verifier) mac(id, ts string, body []byte) []byte {
	m := hmac.New(sha256.New, v.key)
	m.Write([]byte(id))
	m.Write([]byte{'.'})
	m.Write([]byte(ts))
	m.Write([]byte{'.'})
	m.Write(body)
	return m.Sum(nil)
}

// Verify checks the headers and body of a delivery and returns its
// webhook-id. The signature header may list several space-separated
// signatures; one valid v1 signature is enough.
func (v *Verifier) Verify(h http.Header, body []byte) (string, error) {
	id := strings.TrimSpace(h.Get(HeaderID))
	ts := strings.TrimSpace(h.Get(HeaderTimestamp))
	sigs := strings.TrimSpace(h.Get(HeaderSignature))
	if id == "" || ts == "" || sigs == "" {
		return "", ErrMissingHeaders
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return "", ErrBadTimestamp
	}
	tol := v.Tolerance
	if tol <= 0 {
		tol = DefaultTolerance
	}
	if d := v.now().Unix() - sec; math.Abs(float64(d)) > tol.Seconds() {
		return "", ErrBadTimestamp
	}
	want := v.mac(id, ts, body)
	for _, s := range strings.Fields(sigs) {
		version, b64, ok := strings.Cut(s, ",")
		if !ok || version != "v1" {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			continue
		}
		if hmac.Equal(got, want) {
			return id, nil
		}
	}
	return "", ErrSignature
}
