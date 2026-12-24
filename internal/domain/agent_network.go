// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Size limits of the network settings, in bytes. Combine has the same.
const (
	MaxNetworkProxy    = 2 << 10
	MaxNetworkNoProxy  = 16 << 10
	MaxNetworkCABundle = 1 << 20
)

// directHosts are never reached through the proxy.
var directHosts = []string{"localhost", "127.0.0.1", "::1", "host.docker.internal", "host.containers.internal"}

// AgentNetwork says how local workers, and Flow itself for GitHub, reach the
// internet. The zero value means that nothing is set.
type AgentNetwork struct {
	// The proxy URLs may contain a user name and password.
	HTTPProxy  Secret
	HTTPSProxy Secret
	NoProxy    string // as entered; NoProxyList adds to it
	CABundle   string // PEM, trusted in addition to the normal certificates
}

// IsZero reports whether nothing is set.
func (n AgentNetwork) IsZero() bool { return n == AgentNetwork{} }

// Clean normalizes and validates the settings. Its errors name the field and
// never repeat a value.
func (n *AgentNetwork) Clean() error {
	next := *n
	for _, p := range []struct {
		field string
		value *Secret
	}{{"http_proxy", &next.HTTPProxy}, {"https_proxy", &next.HTTPSProxy}} {
		v, err := cleanNetworkValue(p.field, p.value.Reveal(), MaxNetworkProxy, "")
		if err != nil {
			return err
		}
		if err := checkProxy(p.field, v); err != nil {
			return err
		}
		*p.value = Secret(v)
	}
	var err error
	if next.NoProxy, err = cleanNetworkValue("no_proxy", next.NoProxy, MaxNetworkNoProxy, ""); err != nil {
		return err
	}
	if next.CABundle != "" {
		if _, err := cleanNetworkValue("ca_bundle", next.CABundle, MaxNetworkCABundle, "\r\n\t"); err != nil {
			return err
		}
		if next.CABundle, err = cleanCACert("ca_bundle", next.CABundle); err != nil {
			return err
		}
		if next.CABundle == "" {
			return fmt.Errorf("%w: ca_bundle contains no certificate", ErrValidation)
		}
	}
	*n = next
	return nil
}

func cleanNetworkValue(field, v string, limit int, allowed string) (string, error) {
	if len(v) > limit {
		return "", fmt.Errorf("%w: %s must not be longer than %d bytes", ErrValidation, field, limit)
	}
	if strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune(allowed, r) }) {
		return "", fmt.Errorf("%w: %s must not contain line breaks or control characters", ErrValidation, field)
	}
	return strings.TrimSpace(v), nil
}

var proxyHostRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func checkProxy(field, v string) error {
	if v == "" {
		return nil
	}
	// A password that is not URL-encoded could end up in the path, query or
	// fragment, which are shown.
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || (u.Path != "" && u.Path != "/") ||
		strings.ContainsAny(v, "?#") || strings.Count(v, "@") > 1 {
		return fmt.Errorf("%w: %s must be an http:// or https:// URL with a host and no path, query or fragment; URL-encode special characters in the user name and password", ErrValidation, field)
	}
	if _, err := netip.ParseAddr(u.Hostname()); err != nil && !proxyHostRe.MatchString(u.Hostname()) {
		return fmt.Errorf("%w: %s has no valid host", ErrValidation, field)
	}
	if port, err := strconv.Atoi(u.Port()); (u.Port() != "" && (err != nil || port < 1 || port > 65535)) || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("%w: %s has an invalid port", ErrValidation, field)
	}
	password, _ := u.User.Password()
	if strings.ContainsFunc(u.User.Username()+password, unicode.IsControl) {
		return fmt.Errorf("%w: %s must not contain line breaks or control characters", ErrValidation, field)
	}
	return nil
}

// RedactProxy returns a valid proxy URL without its user name and password, and
// whether it had any.
func RedactProxy(proxy Secret) (string, bool) {
	u, err := url.Parse(proxy.Reveal())
	if err != nil {
		return "", false
	}
	had := u.User != nil
	u.User = nil
	return u.String(), had
}

// Fingerprint describes the settings without the proxies' user names and
// passwords; it only says whether there are any. It is "" if nothing is set.
func (n AgentNetwork) Fingerprint() string {
	if n.IsZero() {
		return ""
	}
	httpProxy, httpCreds := RedactProxy(n.HTTPProxy)
	httpsProxy, httpsCreds := RedactProxy(n.HTTPSProxy)
	return fmt.Sprintf("%q %t %q %t %q %q", httpProxy, httpCreds, httpsProxy, httpsCreds, n.NoProxy, n.CABundle)
}

// NoProxyList returns the comma-separated hosts to reach without the proxy:
// those in NoProxy, this machine, and the hosts of serviceURLs.
func (n AgentNetwork) NoProxyList(serviceURLs ...string) string {
	hosts := strings.FieldsFunc(n.NoProxy, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	if slices.Contains(hosts, "*") {
		return "*" // some programs only know it on its own
	}
	hosts = append(hosts, directHosts...)
	for _, raw := range serviceURLs {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Hostname() != "" {
			hosts = append(hosts, strings.ToLower(u.Hostname()))
		}
	}
	seen := map[string]bool{}
	return strings.Join(slices.DeleteFunc(hosts, func(h string) bool {
		dup := seen[h]
		seen[h] = true
		return dup
	}), ",")
}

// ChangedFields names the fields that differ from old.
func (n AgentNetwork) ChangedFields(old AgentNetwork) []string {
	var out []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"http_proxy", n.HTTPProxy != old.HTTPProxy}, {"https_proxy", n.HTTPSProxy != old.HTTPSProxy},
		{"no_proxy", n.NoProxy != old.NoProxy}, {"ca_bundle", n.CABundle != old.CABundle},
	} {
		if f.changed {
			out = append(out, f.name)
		}
	}
	return out
}
