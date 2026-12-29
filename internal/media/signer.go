// SPDX-License-Identifier: Apache-2.0

// Package media keeps the bytes of work item attachments (on the local file
// system or in an S3-compatible bucket) and signs the short-lived playback
// URLs of GET /media/{id}, whose signature is the capability to read them.
package media

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// PathPrefix is where signed media is served, relative to Flow's base URL.
const PathPrefix = "/media/"

// DispositionAttachment asks for a download instead of inline playback.
const DispositionAttachment = "attachment"

// DefaultURLTTL is how long a playback URL stays valid.
const DefaultURLTTL = 15 * time.Minute

// MaxURLTTL caps the lifetime a caller may ask for.
const MaxURLTTL = 24 * time.Hour

// Errors of Verify.
var (
	ErrExpired      = errors.New("media url expired")
	ErrBadSignature = errors.New("media url signature is invalid")
)

// Signer signs and verifies playback URLs with HMAC-SHA256.
type Signer struct {
	secret []byte
	now    func() time.Time
}

// NewSigner returns a signer with secret, which must not be empty.
func NewSigner(secret []byte) (*Signer, error) {
	if len(secret) == 0 {
		return nil, errors.New("media signing secret is empty")
	}
	return &Signer{secret: append([]byte(nil), secret...), now: time.Now}, nil
}

// WithClock sets the clock (for tests). Returns s.
func (s *Signer) WithClock(now func() time.Time) *Signer {
	s.now = now
	return s
}

// Now is the signer's clock.
func (s *Signer) Now() time.Time { return s.now() }

// DeriveKey returns a key for another purpose than playback URLs, which stays
// the same as long as the secret does.
func (s *Signer) DeriveKey(purpose string) []byte {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte("flow-key/v1\n" + purpose))
	return mac.Sum(nil)
}

// payload is what the signature covers: the attachment, the expiry and the
// disposition, so none can be changed without the secret.
func payload(id string, exp int64, disposition string) []byte {
	return []byte("flow-media/v1\n" + id + "\n" + strconv.FormatInt(exp, 10) + "\n" + disposition)
}

// Sign returns the hex signature of id until exp with disposition ("" or
// DispositionAttachment).
func (s *Signer) Sign(id string, exp int64, disposition string) string {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write(payload(id, exp, disposition))
	return hex.EncodeToString(mac.Sum(nil))
}

// URL returns the relative playback URL of id valid for ttl (DefaultURLTTL
// when <= 0, at most MaxURLTTL), and when it expires.
func (s *Signer) URL(id string, ttl time.Duration, disposition string) (string, time.Time) {
	if ttl <= 0 {
		ttl = DefaultURLTTL
	}
	ttl = min(ttl, MaxURLTTL)
	exp := s.now().Add(ttl).Truncate(time.Second)
	v := url.Values{}
	v.Set("exp", strconv.FormatInt(exp.Unix(), 10))
	if disposition != "" {
		v.Set("disposition", disposition)
	}
	v.Set("sig", s.Sign(id, exp.Unix(), disposition))
	return PathPrefix + url.PathEscape(id) + "?" + v.Encode(), exp.UTC()
}

// Verify checks the exp and sig query values of a request for id.
func (s *Signer) Verify(id, exp, sig, disposition string) error {
	e, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || sig == "" {
		return ErrBadSignature
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return ErrBadSignature
	}
	mac := hmac.New(sha256.New, s.secret)
	mac.Write(payload(id, e, disposition))
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrBadSignature
	}
	if s.now().Unix() > e {
		return ErrExpired
	}
	return nil
}

// LoadOrCreateSecret reads the signing secret at path, creating a random one
// (mode 0600) when the file does not exist, so that URLs stay valid across
// restarts.
func LoadOrCreateSecret(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		secret := strings.TrimSpace(string(b))
		if secret == "" {
			return nil, fmt.Errorf("media signing secret %q is empty", path)
		}
		return []byte(secret), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read media signing secret: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generate media signing secret: %w", err)
	}
	secret := hex.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create media signing secret dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// Another process created it first.
		return LoadOrCreateSecret(path)
	}
	if err != nil {
		return nil, fmt.Errorf("create media signing secret: %w", err)
	}
	if _, err := f.WriteString(secret + "\n"); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("write media signing secret: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("write media signing secret: %w", err)
	}
	return []byte(secret), nil
}
