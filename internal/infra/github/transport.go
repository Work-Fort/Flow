// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/net/http/httpproxy"

	"github.com/Work-Fort/Flow/internal/domain"
)

// networkTransport sends each request with the network settings of that moment.
// Without any, it uses env, which follows the proxy variables of the process.
type networkTransport struct {
	settings func(context.Context) (domain.AgentNetwork, error)
	env      http.RoundTripper
	roots    *x509.CertPool // the normal certificates

	mu      sync.Mutex
	current domain.AgentNetwork // what active was made for
	active  *http.Transport     // nil while there are no settings
}

// RoundTrip implements http.RoundTripper.
func (t *networkTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	n, err := t.settings(r.Context())
	if err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, fmt.Errorf("read network settings: %w", err)
	}
	tr := t.transport(n)
	if tr == nil {
		return t.env.RoundTrip(r)
	}
	proxy, _ := tr.Proxy(r) // RoundTrip reports the error
	resp, err := tr.RoundTrip(r)
	if proxy == nil {
		return resp, err
	}
	if err != nil {
		return nil, hideProxy(err, proxy)
	}
	resp.Body = &proxiedBody{ReadCloser: resp.Body, proxy: proxy}
	return resp, nil
}

// transport returns the transport for n, or nil if n is empty.
func (t *networkTransport) transport(n domain.AgentNetwork) *http.Transport {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n == t.current {
		return t.active
	}
	if t.active != nil {
		t.active.CloseIdleConnections()
	}
	t.current, t.active = n, nil
	if n.IsZero() {
		return nil
	}
	roots := t.roots.Clone()
	roots.AppendCertsFromPEM([]byte(n.CABundle))
	proxyFor := (&httpproxy.Config{HTTPProxy: n.HTTPProxy.Reveal(), HTTPSProxy: n.HTTPSProxy.Reveal(), NoProxy: n.NoProxyList()}).ProxyFunc()
	t.active = http.DefaultTransport.(*http.Transport).Clone()
	t.active.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	t.active.Proxy = func(r *http.Request) (*url.URL, error) {
		u, err := proxyFor(r.URL)
		if err != nil {
			return nil, errors.New("the configured proxy is not a valid URL") // err quotes it
		}
		return u, nil
	}
	return t.active
}

// proxiedBody is a response body whose errors do not reveal the proxy.
type proxiedBody struct {
	io.ReadCloser
	proxy *url.URL
}

func (b *proxiedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		err = hideProxy(err, b.proxy)
	}
	return n, err
}

// hideProxy describes err, from a connection through proxy, without the proxy's
// address. Such errors end up in logs, audit events and chat notices.
func hideProxy(err error, proxy *url.URL) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	what := "connection through the configured proxy"
	var (
		op      *net.OpError
		netErr  net.Error
		dns     *net.DNSError
		errno   syscall.Errno
		certErr *tls.CertificateVerificationError
	)
	isOp := errors.As(err, &op)
	if isOp && op.Op == "proxyconnect" {
		what = "connection to the configured proxy"
	}
	reason := err.Error()
	switch {
	case errors.As(err, &netErr) && netErr.Timeout():
		reason = "timed out"
	case errors.As(err, &dns):
		reason = "its name cannot be resolved"
	case errors.As(err, &errno):
		reason = errno.Error()
	case errors.As(err, &certErr):
		reason = "the certificate is not trusted; ca_bundle in the network settings may lack the company's certificates"
	case isOp || reveals(reason, proxy):
		reason = "failed"
	}
	return fmt.Errorf("%s: %s", what, reason)
}

func reveals(text string, proxy *url.URL) bool {
	password, _ := proxy.User.Password()
	for _, v := range []string{proxy.Hostname(), proxy.User.Username(), password} {
		if v != "" && strings.Contains(text, v) {
			return true
		}
	}
	return false
}
