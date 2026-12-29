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
	"syscall"
	"time"

	pushrelayv1 "github.com/Work-Fort/Proto/gen/go/workfort/pushrelay/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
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
func NewUnifiedPush() *UnifiedPush { return newUnifiedPush(publicAddr) }

func newUnifiedPush(allowed func(netip.Addr) bool) *UnifiedPush {
	dialer := &net.Dialer{
		Timeout: requestTimeout,
		// Runs with the address that is about to be connected to, so a name
		// can't resolve to something else than was checked.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !allowed(ap.Addr()) {
				return domain.ErrPushEndpointNotAllowed
			}
			return nil
		},
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // a proxy would connect for us, unchecked
	tr.DialContext = dialer.DialContext
	return &UnifiedPush{
		client: newClient(tr),
		resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		allowed: allowed,
		now:     time.Now,
	}
}

// reserved are address ranges that net/netip has no method for.
var reserved = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		// Inside 2000::/3: protocol assignments with Teredo, documentation, 6to4.
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

var globalUnicast6 = netip.MustParsePrefix("2000::/3")

// publicAddr reports whether a is an address on the public internet.
func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.Zone() != "" || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	if a.Is6() && !globalUnicast6.Contains(a) {
		return false
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return false
		}
	}
	return true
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
