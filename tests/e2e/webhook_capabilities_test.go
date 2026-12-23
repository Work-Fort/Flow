// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// Each webhook route accepts only its own source's capability, on the main and
// the mTLS listener. The Sharkfin route still accepts plain webhook:receive.
func TestWebhookCapabilities(t *testing.T) {
	const suffix = ".services.example.internal"
	dir := t.TempDir()
	caCert, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", caCert, caKey, "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})

	polPath := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{"flow": [
		{"project": "*", "principals": ["hook-combine"], "capabilities": ["webhook:receive:combine"]},
		{"project": "*", "principals": ["hook-plain"], "capabilities": ["webhook:receive"]},
		{"project": "*", "principals": ["hook-sharkfin"], "capabilities": ["webhook:receive:sharkfin"]}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(polPath),
		harness.WithEnvMTLS(harness.MTLSOpts{CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: suffix}),
	)
	defer env.Cleanup(t)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	bodies := map[string]string{
		"sharkfin": `{"event": "a2ui.responded"}`,
		"combine":  `{}`,
	}
	for _, c := range []struct {
		name              string
		sharkfin, combine bool
	}{
		{"hook-combine", false, true},
		{"hook-plain", true, false},
		{"hook-sharkfin", true, false},
		{"hook-none", false, false},
	} {
		certFile, keyFile := writeE2ESignedCert(t, dir, c.name, caCert, caKey, "ignored", []string{c.name + suffix}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
		pair, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			t.Fatal(err)
		}
		mtls := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, RootCAs: pool,
		}}}
		for _, l := range []struct {
			name, base, token string
			client            *http.Client
		}{
			{"main", env.Daemon.BaseURL(), env.Daemon.SignJWT("sub-"+c.name, c.name, c.name, "service"), &http.Client{Timeout: 5 * time.Second}},
			{"mTLS", env.Daemon.MTLSBaseURL(), "", mtls},
		} {
			for route, allowed := range map[string]bool{"sharkfin": c.sharkfin, "combine": c.combine} {
				req, err := http.NewRequest(http.MethodPost, l.base+"/v1/webhooks/"+route, strings.NewReader(bodies[route]))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				if route == "combine" {
					req.Header.Set("X-Combine-Event", "push")
				}
				if l.token != "" {
					req.Header.Set("Authorization", "Bearer "+l.token)
				}
				resp, err := l.client.Do(req)
				if err != nil {
					t.Fatalf("%s on %s, %s listener: %v", c.name, route, l.name, err)
				}
				resp.Body.Close()
				want := http.StatusForbidden
				if allowed {
					want = http.StatusNoContent
				}
				if resp.StatusCode != want {
					t.Errorf("%s on %s, %s listener: status = %d, want %d", c.name, route, l.name, resp.StatusCode, want)
				}
			}
		}
		mtls.CloseIdleConnections()
	}
}
