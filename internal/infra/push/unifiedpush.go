// SPDX-License-Identifier: Apache-2.0
package push

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	pushrelayv1 "github.com/Work-Fort/Proto/gen/go/workfort/pushrelay/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/publicnet"
)

const (
	maxEndpointLength = 2048
	resolveTimeout    = 3 * time.Second
	// unifiedPushTTL is how long the push server keeps a wake for a device that
	// is offline, in seconds.
	unifiedPushTTL = "86400"
)

// UnifiedPush wakes devices at their own UnifiedPush endpoint (RFC 8030). Users
// choose the endpoint, so it may only be a public address: that is checked at
// registration, and again on the address of every connection, after the name
// was resolved.
type UnifiedPush struct {
	client  *http.Client
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	allowed func(netip.Addr) bool
	now     func() time.Time
}

// NewUnifiedPush returns the UnifiedPush sender.
func NewUnifiedPush() *UnifiedPush { return newUnifiedPush(publicnet.Public) }

func newUnifiedPush(allowed func(netip.Addr) bool) *UnifiedPush {
	tr := publicnet.Transport(requestTimeout, allowed, domain.ErrPushEndpointNotAllowed)
	return &UnifiedPush{
		client: newClient(tr),
		resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		allowed: allowed,
		now:     time.Now,
	}
}

func parseEndpoint(raw string) (*url.URL, error) {
	refuse := func(why string) (*url.URL, error) {
		return nil, fmt.Errorf("%w: %s", domain.ErrPushEndpointNotAllowed, why)
	}
	if len(raw) > maxEndpointLength {
		return refuse("it is too long")
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil: // err has the endpoint in its text
		return refuse("it is not a URL")
	case u.Scheme != "https" || u.Hostname() == "":
		return refuse("it must be an https URL")
	case u.User != nil || u.Fragment != "":
		return refuse("it must not have credentials or a fragment")
	}
	return u, nil
}

// CheckEndpoint implements domain.PushEndpointChecker.
func (p *UnifiedPush) CheckEndpoint(ctx context.Context, endpoint string) error {
	u, err := parseEndpoint(endpoint)
	if err != nil {
		return err
	}
	var addrs []netip.Addr
	host := strings.TrimSuffix(u.Hostname(), ".")
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
		defer cancel()
		if addrs, err = p.resolve(ctx, host); err != nil || len(addrs) == 0 {
			return fmt.Errorf("%w: its host can't be resolved", domain.ErrPushEndpointNotAllowed)
		}
	}
	for _, a := range addrs {
		if !p.allowed(a) {
			return fmt.Errorf("%w: its host is not a public address", domain.ErrPushEndpointNotAllowed)
		}
	}
	return nil
}

// Wake implements domain.PushSender. The body is the same envelope that the
// relay sends, so a device handles both alike.
func (p *UnifiedPush) Wake(ctx context.Context, reg domain.PushRegistration, _ string) error {
	u, err := parseEndpoint(reg.Target.Reveal())
	if err != nil {
		return fmt.Errorf("%w: %w", domain.ErrPushRejected, err)
	}
	body, err := wire.Marshal(&pushrelayv1.WakeEnvelope{V: 1, Route: reg.ID})
	if err != nil {
		return fmt.Errorf("push: encode wake: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: the endpoint can't be used", domain.ErrPushRejected)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("TTL", unifiedPushTTL)
	req.Header.Set("Urgency", "high")
	resp, err := do(p.client, req)
	if errors.Is(err, domain.ErrPushEndpointNotAllowed) {
		return fmt.Errorf("%w: %w", domain.ErrPushRejected, domain.ErrPushEndpointNotAllowed)
	}
	if err != nil {
		return err
	}
	return result(resp, p.now())
}
