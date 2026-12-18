// SPDX-License-Identifier: Apache-2.0
package hive_test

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
	"sync"
	"testing"
	"time"

	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

type configPKI struct {
	dir    string
	ca     *x509.Certificate
	caKey  *ecdsa.PrivateKey
	caPath string
	pool   *x509.CertPool
}

func newConfigPKI(t *testing.T) *configPKI {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "hive-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(der)
	caPath := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return &configPKI{dir: dir, ca: ca, caKey: key, caPath: caPath, pool: pool}
}

func (p *configPKI) leaf(t *testing.T, name string, eku x509.ExtKeyUsage) (certPath, keyPath string, pair tls.Certificate) {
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
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{eku},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.ca, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certPath = filepath.Join(p.dir, name+".crt")
	keyPath = filepath.Join(p.dir, name+".key")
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

// recorder answers every role lookup and records the Authorization headers.
type recorder struct {
	mu    sync.Mutex
	auths []string
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.auths = append(r.auths, req.Header.Get("Authorization"))
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"id":"role-dev","name":"developer"}`))
}

func (r *recorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.auths) == 0 {
		return "<none>"
	}
	return r.auths[len(r.auths)-1]
}

func (p *configPKI) tlsServer(t *testing.T, h http.Handler, requireClientCert bool) *httptest.Server {
	t.Helper()
	_, _, serverPair := p.leaf(t, "hive-server", x509.ExtKeyUsageServerAuth)
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverPair}, MinVersion: tls.VersionTLS13}
	if requireClientCert {
		srv.TLS.ClientAuth = tls.RequireAndVerifyClientCert
		srv.TLS.ClientCAs = p.pool
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestNewWithConfig_Validation(t *testing.T) {
	cases := map[string]svcclient.Config{
		"missing base URL": {Token: "t"},
		"blank base URL":   {BaseURL: "  /", Token: "t"},
		"cert without key": {BaseURL: "https://hive.test", ClientCert: "c.pem"},
		"key without cert": {BaseURL: "https://hive.test", ClientKey: "k.pem"},
		"bad CA file":      {BaseURL: "https://hive.test", CACert: "/nonexistent/ca.pem"},
		"bad client pair":  {BaseURL: "https://hive.test", ClientCert: "/nonexistent/c.pem", ClientKey: "/nonexistent/k.pem"},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := hiveinfra.NewWithConfig(cfg); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestNewWithConfig_MTLSSendsNoBearer(t *testing.T) {
	pki := newConfigPKI(t)
	rec := &recorder{}
	srv := pki.tlsServer(t, rec, true)
	certPath, keyPath, _ := pki.leaf(t, "flow-client", x509.ExtKeyUsageClientAuth)

	a, err := hiveinfra.NewWithConfig(svcclient.Config{
		BaseURL: srv.URL + "/", ClientCert: certPath, ClientKey: keyPath, CACert: pki.caPath,
		Token: "must-not-be-sent",
	})
	if err != nil {
		t.Fatalf("NewWithConfig: %v", err)
	}
	r, err := a.ResolveRole(context.Background(), "role-dev")
	if err != nil {
		t.Fatalf("ResolveRole over mTLS: %v", err)
	}
	if r.Name != "developer" {
		t.Fatalf("role = %+v", r)
	}
	if got := rec.last(); got != "" {
		t.Fatalf("Authorization under mTLS = %q, want none", got)
	}

	// Without a client certificate the server refuses the handshake.
	noCert, err := hiveinfra.NewWithConfig(svcclient.Config{BaseURL: srv.URL, CACert: pki.caPath})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noCert.ResolveRole(context.Background(), "role-dev"); err == nil {
		t.Fatal("expected handshake failure without client certificate")
	}
}

func TestNewWithConfig_CustomCAStaticToken(t *testing.T) {
	pki := newConfigPKI(t)
	rec := &recorder{}
	srv := pki.tlsServer(t, rec, false)

	a, err := hiveinfra.NewWithConfig(svcclient.Config{BaseURL: srv.URL, CACert: pki.caPath, Token: "  hvk_static \n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ResolveRole(context.Background(), "role-dev"); err != nil {
		t.Fatalf("ResolveRole: %v", err)
	}
	if got := rec.last(); got != "Bearer hvk_static" {
		t.Fatalf("Authorization = %q", got)
	}

	// Without the custom CA the server is not trusted.
	untrusted, err := hiveinfra.NewWithConfig(svcclient.Config{BaseURL: srv.URL, Token: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := untrusted.ResolveRole(context.Background(), "role-dev"); err == nil {
		t.Fatal("expected TLS verification failure without CA")
	}
}

func TestNewWithConfig_TokenFileRotation(t *testing.T) {
	pki := newConfigPKI(t)
	rec := &recorder{}
	srv := pki.tlsServer(t, rec, false)
	tokenFile := filepath.Join(t.TempDir(), "hive.token")
	if err := os.WriteFile(tokenFile, []byte("hvk_one\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	a, err := hiveinfra.NewWithConfig(svcclient.Config{
		BaseURL: srv.URL, CACert: pki.caPath, TokenFile: tokenFile, Token: "ignored-static",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := a.ResolveRole(ctx, "role-dev"); err != nil {
		t.Fatal(err)
	}
	if got := rec.last(); got != "Bearer hvk_one" {
		t.Fatalf("first Authorization = %q", got)
	}
	if err := os.WriteFile(tokenFile, []byte("hvk_two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ResolveRole(ctx, "role-dev"); err != nil {
		t.Fatal(err)
	}
	if got := rec.last(); got != "Bearer hvk_two" {
		t.Fatalf("rotated Authorization = %q", got)
	}

	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ResolveRole(ctx, "role-dev"); err == nil {
		t.Fatal("expected error when the token file is unreadable")
	}
}
