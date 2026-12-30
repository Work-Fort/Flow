// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func TestDaemon_ScopedKeyLifecycleAndAuth(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	adminTok := env.Daemon.SignJWT("usr-admin", "alice", "Alice", "user")
	admin := harness.NewClient(env.Daemon.BaseURL(), adminTok)

	var created struct {
		Key struct {
			ID string `json:"id"`
		} `json:"key"`
		Plaintext string `json:"plaintext_api_key"`
	}
	st, body, err := admin.PostJSON("/v1/keys", map[string]any{
		"name": "agent-key", "principal": "agent-ops", "project": "flow", "groups": []string{"ops"},
	}, &created)
	if err != nil || st != http.StatusCreated {
		t.Fatalf("create key: status=%d body=%s err=%v", st, body, err)
	}
	if !strings.HasPrefix(created.Plaintext, "flk_") {
		t.Fatalf("unexpected key prefix: %q", created.Plaintext)
	}

	// Valid flk_ key works under Bearer.
	keyClient := harness.NewClient(env.Daemon.BaseURL(), created.Plaintext)
	if st, body, err := keyClient.GetJSON("/v1/templates", nil); err != nil || st != http.StatusOK {
		t.Fatalf("flk_ GET /v1/templates: status=%d body=%s err=%v", st, body, err)
	}

	// Invalid flk_ key returns 401.
	badKeyClient := harness.NewClient(env.Daemon.BaseURL(), "flk_0000000000000000000000000000000000000000000000000000000000000000")
	if st, _, _ := badKeyClient.GetJSON("/v1/templates", nil); st != http.StatusUnauthorized {
		t.Fatalf("invalid flk_ status = %d, want 401", st)
	}

	// Revoked flk_ key returns 401.
	if st, body, err := admin.DeleteJSON("/v1/keys/" + created.Key.ID); err != nil || st != http.StatusNoContent {
		t.Fatalf("revoke key: status=%d body=%s err=%v", st, body, err)
	}
	if st, _, _ := keyClient.GetJSON("/v1/templates", nil); st != http.StatusUnauthorized {
		t.Fatalf("revoked flk_ status = %d, want 401", st)
	}
}

func TestDaemon_PolicyEnforcementAndSIGHUP(t *testing.T) {
	polPath := filepath.Join(t.TempDir(), "permissions.hujson")
	initial := `{
		// Unknown top-level keys must be ignored.
		"channels": {"general": ["*"]},
		"hive": [{"team": "*", "principals": ["group:admin"], "capabilities": ["*"]}],
		"groups": {
			"admin": ["alice"],
			"ops": ["agent-alpha"]
		},
		"flow": [
			{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
			{"project": "self", "principals": ["group:ops"], "capabilities": ["project:read"]}
		]
	}`
	if err := os.WriteFile(polPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	dbArgs := harness.KeptDB(t)
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(polPath), harness.WithEnvExtraArgs(dbArgs...))
	defer env.Cleanup(t)

	aliceTok := env.JWKS.SignJWTWithGroups("u1", "alice", "Alice", nil)
	alice := harness.NewClient(env.Daemon.BaseURL(), aliceTok)

	var p1, p2 struct {
		ID string `json:"id"`
	}
	if st, body, err := alice.PostJSON("/v1/projects", map[string]any{"name": "alpha", "channel_name": "#alpha"}, &p1); err != nil || st != http.StatusCreated {
		t.Fatalf("create alpha: %d %s %v", st, body, err)
	}
	if st, body, err := alice.PostJSON("/v1/projects", map[string]any{"name": "beta", "channel_name": "#beta"}, &p2); err != nil || st != http.StatusCreated {
		t.Fatalf("create beta: %d %s %v", st, body, err)
	}

	// Mint scoped key for agent-alpha bound to project "alpha".
	var opsKey struct {
		Plaintext string `json:"plaintext_api_key"`
	}
	if st, body, err := alice.PostJSON("/v1/keys", map[string]any{
		"name": "ops", "principal": "agent-alpha", "project": "alpha",
	}, &opsKey); err != nil || st != http.StatusCreated {
		t.Fatalf("create ops key: %d %s %v", st, body, err)
	}
	ops := harness.NewClient(env.Daemon.BaseURL(), opsKey.Plaintext)

	// Allowed on self project, denied on other project and global write.
	if st, _, _ := ops.GetJSON("/v1/projects/"+p1.ID, nil); st != http.StatusOK {
		t.Fatalf("ops GET own project = %d, want 200", st)
	}
	if st, _, _ := ops.GetJSON("/v1/projects/"+p2.ID, nil); st != http.StatusForbidden {
		t.Fatalf("ops GET other project = %d, want 403", st)
	}

	// Bob is denied before SIGHUP reload.
	bobTok := env.JWKS.SignJWTWithGroups("u2", "bob", "Bob", nil)
	bob := harness.NewClient(env.Daemon.BaseURL(), bobTok)
	if st, _, _ := bob.GetJSON("/v1/projects/"+p1.ID, nil); st != http.StatusForbidden {
		t.Fatalf("bob before reload = %d, want 403", st)
	}

	// The file was only the seed: changing it does nothing. An offline import
	// takes effect on SIGHUP.
	updated := `{
		"groups": {"admin": ["alice", "bob"]},
		"flow": [{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]}]
	}`
	if err := os.WriteFile(polPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	sighup := func() {
		t.Helper()
		if err := syscall.Kill(env.Daemon.PID(), syscall.SIGHUP); err != nil {
			t.Fatalf("SIGHUP: %v", err)
		}
	}
	sighup()
	time.Sleep(500 * time.Millisecond) // longer than a file watcher would take
	if st, _, _ := bob.GetJSON("/v1/projects/"+p1.ID, nil); st != http.StatusForbidden {
		t.Fatalf("bob after a change of the seeded file = %d, want 403", st)
	}
	if out, err := exec.Command(env.Daemon.Binary(), append([]string{"admin", "policy", "import", polPath}, dbArgs...)...).CombinedOutput(); err != nil {
		t.Fatalf("offline import: %v: %s", err, out)
	}
	sighup()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st, _, _ := bob.GetJSON("/v1/projects/"+p1.ID, nil); st == http.StatusOK {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("bob was not granted access after SIGHUP policy reload")
}

func TestDaemon_MTLSListener(t *testing.T) {
	dir := t.TempDir()
	caCert, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", caCert, caKey, "127.0.0.1", []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	cliCert, cliKey := writeE2ESignedCert(t, dir, "cli", caCert, caKey, "ignored", []string{"agent-mtls.agents.example.internal"}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})

	polPath := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{
		"flow": [{"project": "*", "principals": ["agent-mtls"], "capabilities": ["template:read"]}]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(polPath),
		harness.WithEnvMTLS(harness.MTLSOpts{
			CertFile:     srvCert,
			KeyFile:      srvKey,
			ClientCAFile: caPath,
			SANSuffix:    ".agents.example.internal",
		}),
	)
	defer env.Cleanup(t)

	pair, err := tls.LoadX509KeyPair(cliCert, cliKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{pair},
				RootCAs:      pool,
			},
		},
	}

	resp, err := client.Get(env.Daemon.MTLSBaseURL() + "/v1/templates")
	if err != nil {
		t.Fatalf("mTLS GET /v1/templates: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mTLS status = %d, want 200", resp.StatusCode)
	}

	// Untrusted client cert must fail TLS handshake.
	badCA, badKey, _ := writeE2ETestCA(t, dir, "untrusted")
	badCert, badLeafKey := writeE2ESignedCert(t, dir, "bad", badCA, badKey, "evil", []string{"evil.agents.example.internal"}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	badPair, _ := tls.LoadX509KeyPair(badCert, badLeafKey)
	badClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{badPair},
				RootCAs:      pool,
			},
		},
	}
	if _, err := badClient.Get(env.Daemon.MTLSBaseURL() + "/v1/templates"); err == nil {
		t.Fatal("expected TLS handshake failure for untrusted client cert")
	}
}

func TestDaemon_RejectsServiceTokenCLIFlag(t *testing.T) {
	binary := os.Getenv("FLOW_BINARY")
	if binary == "" {
		binary = "../../build/flow"
	}
	cmd := exec.Command(binary, "daemon", "--service-token", "leak")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit when passing removed --service-token flag; output=%s", out)
	}
	if !strings.Contains(string(out), "unknown flag") {
		t.Fatalf("expected unknown flag error, got: %s", out)
	}
}

func writeE2ETestCA(t *testing.T, dir, prefix string) (*x509.Certificate, *ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: prefix + "-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(dir, prefix+"-ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, key, caPath
}

func writeE2ESignedCert(t *testing.T, dir, name string, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, dns []string, ips []net.IP, eku []x509.ExtKeyUsage) (string, string) {
	t.Helper()
	return writeE2ESignedCertUntil(t, dir, name, caCert, caKey, cn, dns, ips, eku, time.Now().Add(24*time.Hour))
}

func writeE2ESignedCertUntil(t *testing.T, dir, name string, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, dns []string, ips []net.IP, eku []x509.ExtKeyUsage, notAfter time.Time) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  eku,
		DNSNames:     dns,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(dir, name+".crt")
	keyPath := filepath.Join(dir, name+".key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}
