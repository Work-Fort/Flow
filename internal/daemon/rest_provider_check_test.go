// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/runtime/stub"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// slowTester is a worker runtime whose provider tests take some time.
type slowTester struct {
	*stub.Driver
	take  time.Duration
	ended chan error // how each test ended
}

func (s *slowTester) TestProvider(ctx context.Context, _ domain.WorkerSpec, _ time.Duration) (int, error) {
	select {
	case <-time.After(s.take):
		s.ended <- nil
		return 0, nil
	case <-ctx.Done():
		s.ended <- ctx.Err()
		return 0, ctx.Err()
	}
}

func (s *slowTester) SweepProviderTests(context.Context) error { return nil }

func TestProviderTestRoute(t *testing.T) {
	e := newProvidersEnvWith(t, &slowTester{Driver: stub.New(), ended: make(chan error, 10)}, &workflow.AgentProviderConfig{APIImage: "img"})
	const root = "/v1/agent-providers"
	path := root + "/" + e.do("manager", 201, "POST", root, obj{"name": "work", "kind": "anthropic", "secret": "zz-secret", "model": "claude", "base_url": "http://zz-url"})["id"].(string) + "/test"
	e.seen.Reset()
	for want, body := range map[string]any{"claude": nil, "m2": obj{"model": "m2"}} {
		got := e.do("manager", 200, "POST", path, body)
		if _, err := time.Parse(time.RFC3339, got["tested_at"].(string)); err != nil || got["result"] != "ok" || got["model"] != want || got["duration_ms"] == nil {
			t.Errorf("= %v, %v", got, err)
		}
	}
	e.do("manager", 200, "POST", path, obj{})
	e.do("manager", 422, "POST", path, obj{"model": "a\nb"})
	e.do("manager", 422, "POST", path, obj{"model": 5})
	e.do("manager", 404, "POST", root+"/prv_x/test", nil)
	e.do("reader", 403, "POST", path, nil)
	e.do("worker", 403, "POST", path, nil)
	if strings.Contains(e.seen.String(), "zz-") {
		t.Errorf("a response reveals the key or the URL: %s", e.seen.String())
	}
	e = newProvidersEnvWith(t, stub.New(), nil)
	e.do("manager", 409, "POST", path, nil)
}

// TestProviderTest_OutlivesServerTimeouts runs tests that take longer than the
// server's read and write timeouts, on both listeners.
func TestProviderTest_OutlivesServerTimeouts(t *testing.T) {
	// Huma allows 5 seconds for reading a body, whatever the server's timeouts,
	// and that deadline would end the request too.
	const timeout, take = 200 * time.Millisecond, 5500 * time.Millisecond
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	for i := range 4 { // each can be tested once at a time
		id := fmt.Sprintf("prv_%d", i)
		if err := store.CreateAgentProvider(ctx, &domain.AgentProvider{ID: id, Name: id, Kind: domain.AgentProviderAnthropic, Model: "m", Secret: "k"}); err != nil {
			t.Fatal(err)
		}
	}
	tester := &slowTester{Driver: stub.New(), take: take, ended: make(chan error, 10)}
	pem := writeTestCert(t)
	main, mtls, _, err := NewServers(ServerConfig{
		Evaluators: evaluators.New(),
		Store:      store, Health: NewHealthService(), Workers: tester,
		WorkerDefaults: workflow.WorkerDefaults{AgentProviders: &workflow.AgentProviderConfig{APIImage: "img"}},
		MTLSConfig:     &flowauth.MTLSConfig{Addr: "127.0.0.1:0", CertFile: pem, KeyFile: pem, ClientCAFile: pem},
	})
	if err != nil {
		t.Fatal(err)
	}
	if main.WriteTimeout != 30*time.Second || mtls.WriteTimeout != 30*time.Second {
		t.Errorf("write timeouts %s and %s; other routes must keep 30s", main.WriteTimeout, mtls.WriteTimeout)
	}
	serve := func(srv *http.Server, wrap func(net.Listener) net.Listener) string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv.ReadTimeout, srv.WriteTimeout = timeout, timeout
		go func() { _ = srv.Serve(wrap(ln)) }()
		t.Cleanup(func() { _ = srv.Close() })
		return ln.Addr().String()
	}
	mtlsClient, err := flowauth.NewMTLSHTTPClient(pem, pem, pem, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mainURL := "http://" + serve(main, func(ln net.Listener) net.Listener { return ln })
	mtlsURL := "https://" + serve(mtls, func(ln net.Listener) net.Listener { return tls.NewListener(ln, mtls.TLSConfig) })
	var wg sync.WaitGroup
	for i, tc := range []struct {
		url    string
		client *http.Client
		body   string
	}{
		{mainURL, &http.Client{Timeout: 10 * time.Second}, ""}, {mainURL, &http.Client{Timeout: 10 * time.Second}, `{"model":"m2"}`},
		{mtlsURL, mtlsClient, ""}, {mtlsURL, mtlsClient, `{"model":"m2"}`},
	} {
		wg.Go(func() {
			resp, err := tc.client.Post(fmt.Sprintf("%s/v1/agent-providers/prv_%d/test", tc.url, i), "application/json", strings.NewReader(tc.body))
			if err != nil {
				t.Errorf("%s, body %q: %v", tc.url, tc.body, err)
				return
			}
			defer resp.Body.Close()
			var got struct {
				Result     string `json:"result"`
				DurationMS int64  `json:"duration_ms"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != 200 || got.Result != "ok" || got.DurationMS < take.Milliseconds() {
				t.Errorf("%s, body %q: status %d, %+v, %v", tc.url, tc.body, resp.StatusCode, got, err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	for range 4 {
		<-tester.ended
	}

	// A client that really goes away still ends its test.
	tester.take = time.Minute
	cctx, cancel := context.WithTimeout(ctx, 2*timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, mainURL+"/v1/agent-providers/prv_1/test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("the client did not give up")
	}
	select {
	case err := <-tester.ended:
		if err == nil {
			t.Error("the test went on")
		}
	case <-time.After(5 * time.Second):
		t.Error("the test goes on without its client")
	}
}

// writeTestCert writes one certificate, with its key, that serves as CA, server
// and client.
func writeTestCert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "agent"}, DNSNames: []string{"agent"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cert.pem")
	data := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
