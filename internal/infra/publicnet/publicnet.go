// SPDX-License-Identifier: Apache-2.0

// Package publicnet keeps requests to addresses that others choose away from
// internal networks.
package publicnet

import (
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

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

// Public reports whether a is an address on the public internet.
func Public(a netip.Addr) bool {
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

// Transport returns a transport that connects only to addresses that allowed
// accepts, and fails with refused for others.
func Transport(timeout time.Duration, allowed func(netip.Addr) bool, refused error) *http.Transport {
	dialer := &net.Dialer{
		Timeout: timeout,
		// Runs with the address that is about to be connected to, so a name
		// can't resolve to something else than was checked.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !allowed(ap.Addr()) {
				return refused
			}
			return nil
		},
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // a proxy would connect for us, unchecked
	tr.DialContext = dialer.DialContext
	return tr
}
