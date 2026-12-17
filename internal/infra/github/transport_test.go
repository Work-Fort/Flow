// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// fakeGitHub is only reachable through a forwardProxy, because its name does
// not resolve.
const fakeGitHub = "github.corp.invalid"

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// serve starts a TLS server whose certificate for host the CA signed.
func (ca *testCA) serve(t *testing.T, host string, h http.Handler) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{host}}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.DNSNames, tmpl.IPAddresses = nil, []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.Config.ErrorLog = nil
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

// forwardProxy tunnels CONNECT requests for fakeGitHub to target.
type forwardProxy struct {
	target string
	uses   atomic.Int32
}

func (p *forwardProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.uses.Add(1)
	r.Header.Set("Authorization", r.Header.Get("Proxy-Authorization"))
	if user, pass, _ := r.BasicAuth(); user != "zz-user" || pass != "zz@pass" {
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	if r.Method != http.MethodConnect || r.Host != fakeGitHub+":443" {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	up, err := net.Dial("tcp", p.target)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer up.Close()
	w.WriteHeader(http.StatusOK)
	down, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer down.Close()
	go func() { _, _ = io.Copy(up, buf) }()
	_, _ = io.Copy(down, up)
}

func TestAdapter_NetworkSettings(t *testing.T) {
	ca, proxyCA, fileCA := newTestCA(t), newTestCA(t), newTestCA(t)
	issue := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"number":7}`) })
	target := ca.serve(t, fakeGitHub, issue).Listener.Addr().String()
	plain, secure := &forwardProxy{target: target}, &forwardProxy{target: target}
	plainSrv := httptest.NewServer(plain)
	defer plainSrv.Close()
	secureSrv := proxyCA.serve(t, "127.0.0.1", secure)
	creds := func(address string) domain.Secret {
		return domain.Secret(strings.Replace(address, "://", "://zz-user:zz%40pass@", 1))
	}
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := dead.Addr().String()
	_ = dead.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, []byte(fileCA.pem), 0o600); err != nil {
		t.Fatal(err)
	}

	var settings domain.AgentNetwork
	var settingsErr error
	network := func(context.Context) (domain.AgentNetwork, error) { return settings, settingsErr }
	// One adapter throughout: a change needs no restart.
	ad, err := New(Config{APIBaseURL: "https://" + fakeGitHub, CACert: caFile, Network: network})
	if err != nil {
		t.Fatal(err)
	}
	get := func() error {
		_, err := ad.GetIssue(t.Context(), "a/b", 7)
		return err
	}
	for _, step := range []struct {
		name          string
		n             domain.AgentNetwork
		plain, secure int32  // requests each proxy gets
		want          string // error text; empty means success
	}{
		{"no company certificates", domain.AgentNetwork{HTTPSProxy: creds(plainSrv.URL)}, 1, 0, "certificate is not trusted"},
		{"proxy and certificates", domain.AgentNetwork{HTTPSProxy: creds(plainSrv.URL), CABundle: ca.pem}, 1, 0, ""},
		{"another proxy, over TLS", domain.AgentNetwork{HTTPSProxy: creds(secureSrv.URL), CABundle: ca.pem + proxyCA.pem}, 0, 1, ""},
		{"untrusted proxy", domain.AgentNetwork{HTTPSProxy: creds(secureSrv.URL), CABundle: ca.pem}, 0, 0, "connection to the configured proxy: the certificate is not trusted"},
		{"no credentials", domain.AgentNetwork{HTTPSProxy: domain.Secret(plainSrv.URL), CABundle: ca.pem}, 1, 0, "Proxy Authentication Required"},
		{"dead proxy", domain.AgentNetwork{HTTPSProxy: creds("http://" + deadAddr), CABundle: ca.pem}, 0, 0, "connection refused"},
		{"unknown proxy", domain.AgentNetwork{HTTPSProxy: creds("http://proxy.invalid:1"), CABundle: ca.pem}, 0, 0, "connection to the configured proxy"},
		{"only an http proxy", domain.AgentNetwork{HTTPProxy: creds(plainSrv.URL), CABundle: ca.pem}, 0, 0, fakeGitHub},
		{"no_proxy", domain.AgentNetwork{HTTPSProxy: creds(plainSrv.URL), NoProxy: "corp.invalid", CABundle: ca.pem}, 0, 0, fakeGitHub},
	} {
		settings = step.n
		plain.uses.Store(0)
		secure.uses.Store(0)
		err := get()
		if (err == nil) != (step.want == "") || (err != nil && !strings.Contains(err.Error(), step.want)) {
			t.Errorf("%s: err = %v, want %q", step.name, err, step.want)
		}
		if p, s := plain.uses.Load(), secure.uses.Load(); p != step.plain || s != step.secure {
			t.Errorf("%s: the proxies got %d and %d requests, want %d and %d", step.name, p, s, step.plain, step.secure)
		}
		// Proxy addresses are checked with their ports: a bare "127.0.0.1"
		// also matches a resolver such as 127.0.0.100:53 in a DNS error.
		for _, secret := range []string{"zz-user", "zz@pass", "zz%40pass", plainSrv.Listener.Addr().String(), secureSrv.Listener.Addr().String(), deadAddr, "proxy.invalid"} {
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error reveals %s: %v", step.name, secret, err)
			}
		}
	}

	settingsErr = errors.New("database gone")
	if err := get(); err == nil || !strings.Contains(err.Error(), "database gone") {
		t.Errorf("unreadable settings: %v", err)
	}
	settingsErr = nil

	// --github-ca-cert counts beside the bundle, on direct connections too, and
	// with no settings at all.
	local := fileCA.serve(t, "127.0.0.1", issue)
	if ad, err = New(Config{APIBaseURL: local.URL, CACert: caFile, Network: network}); err != nil {
		t.Fatal(err)
	}
	for _, settings = range []domain.AgentNetwork{{HTTPSProxy: creds("http://" + deadAddr), CABundle: ca.pem}, {}} {
		if err := get(); err != nil {
			t.Errorf("with --github-ca-cert: %v", err)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNetworkTransport_EnvironmentWithoutSettings(t *testing.T) {
	var n domain.AgentNetwork
	envUsed := 0
	tr := &networkTransport{
		settings: func(context.Context) (domain.AgentNetwork, error) { return n, nil },
		env:      roundTripFunc(func(*http.Request) (*http.Response, error) { envUsed++; return nil, errors.New("env") }),
		roots:    x509.NewCertPool(),
	}
	req := httptest.NewRequest(http.MethodGet, "https://"+fakeGitHub, nil)
	for i, want := range []int{1, 1, 2} {
		n = domain.AgentNetwork{}
		if i == 1 {
			n.NoProxy = "x" // any setting replaces the environment
		}
		if _, err := tr.RoundTrip(req); err == nil || envUsed != want {
			t.Errorf("step %d: err = %v, environment used %d times, want %d", i, err, envUsed, want)
		}
	}
}

func TestHideProxy(t *testing.T) {
	proxy := &url.URL{Scheme: "http", Host: "10.1.2.3:3128", User: url.UserPassword("zz-user", "zz-pass")}
	addr := &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 3128}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&net.OpError{Op: "read", Net: "tcp", Addr: addr, Err: os.NewSyscallError("read", syscall.ECONNRESET)}, "through the configured proxy: connection reset"},
		{&net.OpError{Op: "proxyconnect", Net: "tcp", Err: &net.OpError{Op: "dial", Net: "tcp", Addr: addr, Err: os.ErrDeadlineExceeded}}, "to the configured proxy: timed out"},
		{&net.OpError{Op: "read", Net: "tcp", Addr: addr, Err: errors.New("odd")}, "failed"},
		{errors.New("denied for zz-user"), "failed"},
		{errors.New("certificate is valid for 10.1.2.3"), "failed"},
		{fmt.Errorf("dial %s: %w", addr, context.Canceled), "context canceled"},
		{io.ErrUnexpectedEOF, "unexpected EOF"},
	} {
		body := &proxiedBody{ReadCloser: io.NopCloser(errReader{tc.err}), proxy: proxy}
		_, err := body.Read(nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "10.1.2.3") || strings.Contains(err.Error(), "zz-") {
			t.Errorf("%v: got %v, want %q", tc.err, err, tc.want)
		}
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
