// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

// expiringLeaf returns a client certificate for agt-1 that ends at end.
func expiringLeaf(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, end time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(end.UnixNano()),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     end,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		DNSNames:     []string{"agt-1.agents.example.internal"},
	}, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// Vector enroll-expired-certificate-old-session over real TLS connections, for
// both HTTP versions, and for connections from a full and a resumed handshake.
// Flow's own listener offers only HTTP/1.1; the middleware must hold for both.
func TestMTLS_CertificateExpiresOnOpenConnections(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(proto, func(t *testing.T) {
			t.Parallel()
			testCertificateExpiry(t, proto)
		})
	}
}

func testCertificateExpiry(t *testing.T, proto string) {
	dir := t.TempDir()
	ca, caKey, caPath := writeTestCA(t, dir, "expiry")
	srvCert, srvKey := writeSignedLeaf(t, dir, "server", ca, caKey, "127.0.0.1", nil, []net.IP{net.IPv4(127, 0, 0, 1)}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	reloader, err := NewMTLSReloader(MTLSConfig{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath})
	if err != nil {
		t.Fatal(err)
	}
	mw := NewMiddleware(MiddlewareOptions{MTLSOnly: true, MTLSSANSuffix: ".agents.example.internal"})
	srv := httptest.NewUnstartedServer(mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stream" {
			return
		}
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
		}
	})))
	srv.TLS = reloader.TLSConfig()
	if proto == "HTTP/2.0" {
		srv.EnableHTTP2 = true
		perClient := srv.TLS.GetConfigForClient
		srv.TLS.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			cfg, err := perClient(h)
			if err == nil {
				cfg.NextProtos = []string{"h2"}
			}
			return cfg, err
		}
	}
	srv.StartTLS()
	defer srv.Close()

	pool, err := LoadCertPool(caPath)
	if err != nil {
		t.Fatal(err)
	}
	// Certificates have a resolution of one second.
	end := time.Now().Add(8 * time.Second).Truncate(time.Second)
	sessions := tls.NewLRUClientSessionCache(0)
	newClient := func(cert tls.Certificate) *http.Client {
		tr := &http.Transport{
			ForceAttemptHTTP2: proto == "HTTP/2.0",
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: []tls.Certificate{cert}, ClientSessionCache: sessions,
			},
		}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr, Timeout: 20 * time.Second}
	}
	get := func(c *http.Client, path string) (*http.Response, bool, error) {
		reused := false
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		return resp, reused, err
	}

	leaf := expiringLeaf(t, ca, caKey, end)
	// The first connection makes the session that the second one resumes.
	kept := []*http.Client{newClient(leaf), newClient(leaf)}
	var streams []io.ReadCloser
	for i, c := range kept {
		resp, _, err := get(c, "/")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Proto != proto || resp.TLS.DidResume != (i == 1) {
			t.Fatalf("connection %d: %d over %s, resumed: %v", i, resp.StatusCode, resp.Proto, resp.TLS.DidResume)
		}
		// Over HTTP/1.1 the stream needs a connection of its own.
		sc := c
		if proto == "HTTP/1.1" {
			sc = newClient(leaf)
		}
		stream, _, err := get(sc, "/stream")
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Body.Close()
		streams = append(streams, stream.Body)
	}

	for i, s := range streams {
		_, _ = io.Copy(io.Discard, s)
		if late := time.Since(end); late < 0 || late > 3*time.Second {
			t.Errorf("stream %d ended %s after the certificate", i, late)
		}
	}
	for i, c := range kept {
		resp, reused, err := get(c, "/")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !reused || resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "expired") {
			t.Errorf("connection %d after expiry: reused %v, %d %s", i, reused, resp.StatusCode, body)
		}
	}

	// The expired session isn't resumed: the client must show a certificate
	// again, and the old one is refused.
	if resp, _, err := get(newClient(leaf), "/"); err == nil {
		_ = resp.Body.Close()
		t.Errorf("a new connection with the expired certificate: %d", resp.StatusCode)
	}
	// In TLS 1.3 the refusal arrives after the client's handshake, so it races
	// with the first request and the HTTP client may report another error. A
	// connection that only reads always gets the alert.
	alpn := map[string]string{"HTTP/1.1": "http/1.1", "HTTP/2.0": "h2"}[proto]
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", srv.Listener.Addr().String(), &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: []tls.Certificate{leaf}, ClientSessionCache: sessions, NextProtos: []string{alpn},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.ConnectionState().DidResume {
		t.Error("the expired session was resumed")
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "expired certificate") {
		t.Errorf("the expired certificate wasn't refused as expired: %v", err)
	}
	resp, _, err := get(newClient(expiringLeaf(t, ca, caKey, time.Now().Add(time.Hour))), "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.TLS.DidResume {
		t.Errorf("a renewed certificate with the old session: %d, resumed: %v", resp.StatusCode, resp.TLS.DidResume)
	}
}
