// SPDX-License-Identifier: Apache-2.0
package push

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	pushrelayv1 "github.com/Work-Fort/Proto/gen/go/workfort/pushrelay/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	wakePath      = "/v1/wake"
	dpopProofType = "dpop+jwt"
)

// Relay wakes devices through the push relay (workfort.pushrelay.v1). It
// authenticates only with RFC 9449 DPoP, never with a Bearer token.
type Relay struct {
	origin string
	key    func(context.Context) (domain.PushSenderKey, error)
	client *http.Client
	now    func() time.Time
}

// NewRelay returns the sender for the relay at origin. key is asked for the
// sender key at every attempt, so that a rotated one is used at once.
func NewRelay(origin string, key func(context.Context) (domain.PushSenderKey, error)) (*Relay, error) {
	o, err := parseOrigin(origin)
	if err != nil {
		return nil, err
	}
	return &Relay{origin: o, key: key, client: newClient(http.DefaultTransport.(*http.Transport).Clone()), now: time.Now}, nil
}

// Origin returns the relay's origin, without a trailing slash.
func (r *Relay) Origin() string { return r.origin }

// parseOrigin accepts https origins, and http ones on loopback for development.
func parseOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("the push relay URL must be an origin such as https://push.example.com")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback) {
		return "", errors.New("the push relay URL must be https (http only on loopback)")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// Wake implements domain.PushSender. Every attempt has a new proof.
func (r *Relay) Wake(ctx context.Context, reg domain.PushRegistration, idempotencyKey string) error {
	key, err := r.key(ctx)
	if err != nil {
		return err
	}
	target := r.origin + wakePath
	proof, err := newProof(key, http.MethodPost, target, reg.Target.Reveal(), r.now())
	if err != nil {
		return err
	}
	// Every notification of Flow waits for its recipient to act.
	urgency := pushrelayv1.WakeUrgency_WAKE_URGENCY_HIGH
	body, err := wire.Marshal(&pushrelayv1.WakeRequest{Urgency: &urgency})
	if err != nil {
		return fmt.Errorf("push: encode wake: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("push: build wake request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "DPoP "+reg.Target.Reveal())
	req.Header.Set("DPoP", proof)
	// Setting the key also makes net/http repeat a POST on its own when a kept
	// connection breaks, with the same proof. Without GetBody it can't.
	req.Header.Set("Idempotency-Key", idempotencyKey)
	req.GetBody = nil
	resp, err := do(r.client, req)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized && dpopError(resp.Header) == "invalid_token" {
		return domain.ErrPushGrantRefused
	}
	return result(resp, r.now())
}

type proofClaims struct {
	JTI string           `json:"jti"`
	HTM string           `json:"htm"`
	HTU string           `json:"htu"`
	IAT *jwt.NumericDate `json:"iat"`
	ATH string           `json:"ath"`
}

// newProof returns an RFC 9449 proof for one request with token.
func newProof(key domain.PushSenderKey, method, target, token string, now time.Time) (string, error) {
	private, err := key.Private()
	if err != nil {
		return "", err
	}
	// EmbedJWK puts only the public key in the header.
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: private},
		(&jose.SignerOptions{EmbedJWK: true}).WithType(dpopProofType))
	if err != nil {
		return "", fmt.Errorf("push: DPoP signer: %w", err)
	}
	ath := sha256.Sum256([]byte(token))
	proof, err := jwt.Signed(signer).Claims(proofClaims{
		JTI: uuid.NewString(), HTM: method, HTU: target,
		IAT: jwt.NewNumericDate(now), ATH: base64.RawURLEncoding.EncodeToString(ath[:]),
	}).Serialize()
	if err != nil {
		return "", fmt.Errorf("push: sign DPoP proof: %w", err)
	}
	return proof, nil
}

var (
	dpopChallenge  = regexp.MustCompile(`(?i)^\s*DPoP\s+(.*)$`)
	challengeParam = regexp.MustCompile(`([A-Za-z_]+)\s*=\s*(?:"((?:[^"\\]|\\.)*)"|([^\s",]+))`)
)

// dpopError returns the error code of a WWW-Authenticate: DPoP challenge.
func dpopError(h http.Header) string {
	for _, v := range h.Values("WWW-Authenticate") {
		m := dpopChallenge.FindStringSubmatch(v)
		if m == nil {
			continue
		}
		for _, p := range challengeParam.FindAllStringSubmatch(m[1], -1) {
			if strings.EqualFold(p[1], "error") {
				return p[2] + p[3]
			}
		}
	}
	return ""
}
