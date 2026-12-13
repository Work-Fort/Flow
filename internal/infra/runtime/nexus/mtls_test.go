// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

type testPKI struct {
	caCert  *x509.Certificate
	caKey   *ecdsa.PrivateKey
	caPath  string
	caPool  *x509.CertPool
	tempDir string
}

func newTestPKI(t *testing.T) *testPKI {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen ca key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "nexus-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create ca: %v", err)
	}
	ca, _ := x509.ParseCertificate(der)
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return &testPKI{caCert: ca, caKey: key, caPath: caPath, caPool: pool, tempDir: dir}
}

func (p *testPKI) leaf(t *testing.T, name string, eku x509.ExtKeyUsage) (certPath, keyPath string, pair tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{eku},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certPath = filepath.Join(p.tempDir, name+".crt")
	keyPath = filepath.Join(p.tempDir, name+".key")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	pair, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath, pair
}

func TestResolveBearer(t *testing.T) {
	cases := []struct {
		name              string
		resolved, service string
		mtls              bool
		want              string
	}{
		{"explicit token wins without mtls", "nxk_a", "svc", false, "nxk_a"},
		{"explicit token wins with mtls", "nxk_a", "svc", true, "nxk_a"},
		{"service token fallback without mtls", "", "svc", false, "svc"},
		{"no service token forwarded under mtls", "", "svc", true, ""},
		{"nothing configured", "", "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolveBearer(tc.resolved, tc.service, tc.mtls); got != tc.want {
				t.Fatalf("ResolveBearer(%q,%q,%v)=%q want %q", tc.resolved, tc.service, tc.mtls, got, tc.want)
			}
		})
	}
}

func TestNewStrict_FailsClosedOnBadTLSFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewStrict(Config{
		BaseURLs:       []string{"https://127.0.0.1:1"},
		ClientCertFile: filepath.Join(dir, "missing.crt"),
		ClientKeyFile:  filepath.Join(dir, "missing.key"),
	}); err == nil {
		t.Fatal("expected error for missing client keypair, got nil")
	}
	if _, err := NewStrict(Config{
		BaseURLs:       []string{"https://127.0.0.1:1"},
		ClientCertFile: filepath.Join(dir, "only-cert.crt"),
	}); err == nil {
		t.Fatal("expected error for cert without key, got nil")
	}
	bad := filepath.Join(dir, "bad-ca.pem")
	if err := os.WriteFile(bad, []byte("not a pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStrict(Config{
		BaseURLs:   []string{"https://127.0.0.1:1"},
		CACertFile: bad,
	}); err == nil {
		t.Fatal("expected error for invalid CA bundle, got nil")
	}
}

// TestNewStrict_MTLSOnlyNoBearer drives a real driver call against a TLS 1.3
// server that requires a client certificate signed by the test CA, and checks
// that no Authorization header is sent when only mTLS is configured.
func TestNewStrict_MTLSOnlyNoBearer(t *testing.T) {
	pki := newTestPKI(t)
	_, _, serverPair := pki.leaf(t, "nexus-server", x509.ExtKeyUsageServerAuth)
	clientCert, clientKey, _ := pki.leaf(t, "flow-client", x509.ExtKeyUsageClientAuth)

	var sawAuth atomic.Value
	sawAuth.Store("")
	var sawPeer atomic.Bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		sawPeer.Store(r.TLS != nil && len(r.TLS.PeerCertificates) > 0)
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverPair},
		ClientCAs:    pki.caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	defer srv.Close()

	cfg := Config{
		BaseURLs:       []string{srv.URL},
		ClientCertFile: clientCert,
		ClientKeyFile:  clientKey,
		CACertFile:     pki.caPath,
	}
	cfg.ServiceToken = ResolveBearer("", "flow-service-token", cfg.MTLSEnabled())
	drv, err := NewStrict(cfg)
	if err != nil {
		t.Fatalf("NewStrict: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := drv.DeleteVolume(ctx, domain.VolumeRef{Kind: VolumeKind, ID: "drv-test"}); err != nil {
		t.Fatalf("DeleteVolume over mTLS: %v", err)
	}
	if !sawPeer.Load() {
		t.Fatal("server did not see a verified client certificate")
	}
	if got := sawAuth.Load().(string); got != "" {
		t.Fatalf("expected no Authorization header under mTLS-only, got %q", got)
	}
}

// TestNewStrict_MTLSRejectsMissingClientCert proves a CA-only client cannot
// talk to an mTLS-required Nexus listener (the failure is surfaced, not masked).
func TestNewStrict_MTLSRejectsMissingClientCert(t *testing.T) {
	pki := newTestPKI(t)
	_, _, serverPair := pki.leaf(t, "nexus-server", x509.ExtKeyUsageServerAuth)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverPair},
		ClientCAs:    pki.caPool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	defer srv.Close()

	drv, err := NewStrict(Config{BaseURLs: []string{srv.URL}, CACertFile: pki.caPath})
	if err != nil {
		t.Fatalf("NewStrict: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := drv.DeleteVolume(ctx, domain.VolumeRef{Kind: VolumeKind, ID: "drv-test"}); err == nil {
		t.Fatal("expected handshake failure without client certificate")
	}
}
