// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// PushTransport is how a wake reaches a device.
type PushTransport string

const (
	// PushTransportRelay goes through the push relay (FCM, APNs).
	PushTransportRelay PushTransport = "relay"
	// PushTransportUnifiedPush goes directly to the device's own endpoint.
	PushTransportUnifiedPush PushTransport = "unifiedpush"
)

// MaxPushRegistrations is how many devices one person can register.
const MaxPushRegistrations = 32

var (
	// ErrPushRegistrationNotFound is returned for a registration that doesn't
	// exist or may not be woken.
	ErrPushRegistrationNotFound = errors.New("push registration not found")
	// ErrPushStaleGeneration refuses to replace a registration by an older one.
	ErrPushStaleGeneration = errors.New("a newer generation of this push registration exists")
	// ErrTooManyPushRegistrations is returned above MaxPushRegistrations.
	ErrTooManyPushRegistrations = errors.New("too many push registrations")
	// ErrPushEndpointNotAllowed refuses a UnifiedPush endpoint. It never has
	// the endpoint in its text.
	ErrPushEndpointNotAllowed = errors.New("push endpoint not allowed")
)

// PushSenderKey is the Ed25519 key with which this Flow proves to the push
// relay that a wake comes from it. It is used for nothing else and shared with
// no other service.
type PushSenderKey struct {
	// ID is the RFC 7638 SHA-256 thumbprint of the public key.
	ID        string
	Seed      Secret // base64url of the 32-byte private seed
	CreatedAt time.Time
}

// NewPushSenderKey generates a key.
func NewPushSenderKey() (PushSenderKey, error) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return PushSenderKey{}, fmt.Errorf("generate push sender key: %w", err)
	}
	k := PushSenderKey{
		Seed:      Secret(base64.RawURLEncoding.EncodeToString(private.Seed())),
		CreatedAt: time.Now().UTC().Truncate(time.Second),
	}
	k.ID, err = k.thumbprint()
	return k, err
}

// Private returns the private key.
func (k PushSenderKey) Private() (ed25519.PrivateKey, error) {
	seed, err := base64.RawURLEncoding.DecodeString(k.Seed.Reveal())
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the stored push sender key is damaged")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// PublicX returns the public key as the "x" member of its JWK.
func (k PushSenderKey) PublicX() (string, error) {
	private, err := k.Private()
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(private.Public().(ed25519.PublicKey)), nil
}

func (k PushSenderKey) thumbprint() (string, error) {
	x, err := k.PublicX()
	if err != nil {
		return "", err
	}
	// RFC 7638: the required members in lexical order, without spaces.
	sum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"` + x + `"}`))
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// PushOwner is the person whose device is woken. Issuer and Subject identify
// them. The rest is from their latest sign-in: the policy needs it to decide
// what they may be woken for.
type PushOwner struct {
	Issuer   string
	Subject  string
	Username string
	Project  string
	Groups   []string
}

// PushRegistration is a device that a person wants to be woken.
type PushRegistration struct {
	Owner PushOwner
	// ID is the relay's, or for UnifiedPush one that Flow chose. It isn't a
	// secret.
	ID         string
	Generation uint32 // 0 for UnifiedPush
	Transport  PushTransport
	// Target is the wake token, or for UnifiedPush the endpoint URL.
	Target      Secret
	DeviceLabel string
	CreatedAt   time.Time
	ExpiresAt   *time.Time // nil: doesn't expire

	// WokenID is the last notification that an accepted wake stands for.
	WokenID int64
	// WakeKey is the idempotency key of the wake that is under way, or empty.
	// Every attempt has the same one, also after a restart.
	WakeKey string
	// WakeUpTo is the last notification that this wake stands for. Later ones
	// need another wake: the receiver ignores a key that it already had.
	WakeUpTo int64
}

// PushSender makes one attempt to wake a device. Besides the errors below, any
// error is temporary. No error has the target in its text.
type PushSender interface {
	Wake(ctx context.Context, r PushRegistration, idempotencyKey string) error
}

// PushEndpointChecker reports whether a UnifiedPush endpoint may be used, or
// an error that wraps ErrPushEndpointNotAllowed.
type PushEndpointChecker interface {
	CheckEndpoint(ctx context.Context, endpoint string) error
}

var (
	// ErrPushGone means that the device is definitively gone.
	ErrPushGone = errors.New("push: the device is gone")
	// ErrPushGrantRefused means that the relay no longer accepts the wake token.
	ErrPushGrantRefused = errors.New("push: the grant was refused")
	// ErrPushRejected means that trying this wake again is no use.
	ErrPushRejected = errors.New("push: the wake was rejected")
)

// PushRetryLaterError is a temporary failure for which the receiver said how
// long to wait.
type PushRetryLaterError struct {
	Status int
	After  time.Duration
}

func (e *PushRetryLaterError) Error() string {
	return fmt.Sprintf("push: status %d, retry after %s", e.Status, e.After)
}

// PushStore keeps the sender key and the registrations.
type PushStore interface {
	// PushSenderKey returns the sender key; the first call makes it.
	PushSenderKey(ctx context.Context) (PushSenderKey, error)

	// SavePushRegistration adds r, or replaces the owner's registration with
	// the same ID unless that has a newer generation (ErrPushStaleGeneration).
	// A new one is woken only for notifications that come after it. A suspended
	// grant stays suspended as long as its target is the same. It returns the
	// stored registration.
	SavePushRegistration(ctx context.Context, r PushRegistration, now time.Time) (*PushRegistration, error)
	// ListPushRegistrations returns the owner's unexpired registrations,
	// oldest first.
	ListPushRegistrations(ctx context.Context, o PushOwner, now time.Time) ([]PushRegistration, error)
	// DeletePushRegistration does nothing when the owner has no such
	// registration.
	DeletePushRegistration(ctx context.Context, o PushOwner, id string) error
	// RefreshPushOwner stores what a new sign-in says about the owner in all of
	// their registrations.
	RefreshPushOwner(ctx context.Context, o PushOwner) error

	// ListPushTargets returns the registrations that may be woken, neither
	// expired nor suspended, by owner.
	ListPushTargets(ctx context.Context, now time.Time) ([]PushRegistration, error)
	// GetPushTarget returns one registration by the rules of ListPushTargets,
	// or ErrPushRegistrationNotFound.
	GetPushTarget(ctx context.Context, o PushOwner, id string, now time.Time) (*PushRegistration, error)
	// BeginPushWake stores that a wake of r with key is under way, which stands
	// for the notifications up to upTo. It does nothing while another one is, or
	// when r's generation is no longer the stored one.
	BeginPushWake(ctx context.Context, r PushRegistration, key string, upTo int64) error
	// FinishPushWake ends the wake with key.
	FinishPushWake(ctx context.Context, r PushRegistration, key string) error
	// DeletePushGrant removes r only if its generation is still the stored one,
	// and reports whether it did.
	DeletePushGrant(ctx context.Context, r PushRegistration) (bool, error)
	// SuspendPushGrant stops wakes with r's target, if it is still the stored
	// one, and keeps the registration.
	SuspendPushGrant(ctx context.Context, r PushRegistration, now time.Time) error
	// PruneExpiredPushRegistrations removes what expired before now.
	PruneExpiredPushRegistrations(ctx context.Context, now time.Time) error
}
