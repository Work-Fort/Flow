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
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/runtime/docker"
)

func resetWakeViper(t *testing.T) {
	t.Helper()
	t.Cleanup(viper.Reset)
	viper.Reset()
	viper.Set("wake-controller", true)
	viper.Set("wake-cooldown", 30*time.Second)
}

// The waker is there also when the controller is off: the runtime settings can
// switch it on later.
func TestInjectWakeControllerSwitchedOff(t *testing.T) {
	resetWakeViper(t)
	viper.Set("wake-controller", false)
	viper.Set("hive-url", "https://hive.example")
	var cfg flowDaemon.ServerConfig
	viaPylon, err := injectWakeController(&cfg, "svc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentWaker == nil || viaPylon {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestInjectWakeControllerPylonFallback(t *testing.T) {
	resetWakeViper(t)
	viper.Set("wake-cooldown", 7*time.Second)
	var cfg flowDaemon.ServerConfig
	viaPylon, err := injectWakeController(&cfg, "svc", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentWaker != nil || !viaPylon || cfg.WakeCooldown != 7*time.Second {
		t.Fatalf("cfg = %+v", cfg)
	}
	viper.Set("wake-cooldown", -time.Second)
	if _, err := injectWakeController(&cfg, "svc", nil); err == nil {
		t.Fatal("negative cooldown accepted")
	}
}

func TestInjectWakeControllerLocal(t *testing.T) {
	resetWakeViper(t)
	viper.Set("worker-runtime", "local")
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		_, _ = io.WriteString(w, `{"cores":3}`)
	}))
	defer srv.Close()
	drv, err := docker.New(docker.Config{MaxWorkers: 1})
	if err != nil {
		t.Fatal(err)
	}
	specOf := func(cfg flowDaemon.ServerConfig) *domain.AgentWakeSpec {
		t.Helper()
		if cfg.AgentWaker != nil || !cfg.LocalAgentWake || cfg.AgentWakeSpecs == nil {
			t.Fatalf("cfg = %+v", cfg)
		}
		spec, err := cfg.AgentWakeSpecs.GetAgentWakeSpec(context.Background(), "agent-a")
		if err != nil || spec == nil {
			t.Fatalf("spec %+v err %v", spec, err)
		}
		return spec
	}

	// The seeded Hive peer, when there is no --hive-url.
	stored := &domain.LocalSettings{Peers: map[string]domain.LocalPeer{"hive": {BaseURL: srv.URL, AdminKey: "hive-admin"}}}
	cfg := flowDaemon.ServerConfig{Workers: drv}
	if viaPylon, err := injectWakeController(&cfg, "svc", stored); err != nil || viaPylon {
		t.Fatal(err)
	}
	if spec := specOf(cfg); spec.Cores != 3 || auth != "Bearer hive-admin" || path != "/v1/agents/agent-a/wake-spec" {
		t.Fatalf("spec %+v auth %q path %s", spec, auth, path)
	}

	// --hive-url wins.
	viper.Set("hive-url", srv.URL)
	cfg = flowDaemon.ServerConfig{Workers: drv}
	if viaPylon, err := injectWakeController(&cfg, "svc", stored); err != nil || viaPylon {
		t.Fatal(err)
	}
	if specOf(cfg); auth != "Bearer svc" {
		t.Fatalf("auth %q", auth)
	}

	// Neither: Pylon's Hive, if any, is found later.
	viper.Set("hive-url", "")
	cfg = flowDaemon.ServerConfig{Workers: drv}
	if _, err := injectWakeController(&cfg, "svc", nil); err != nil {
		t.Fatal(err)
	}
	if !cfg.LocalAgentWake || cfg.AgentWakeSpecs != nil || cfg.AgentWaker != nil {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestInjectWakeControllerHiveToken(t *testing.T) {
	resetWakeViper(t)
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"waking"}`)
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "hive-token")
	if err := os.WriteFile(tokenFile, []byte("hive-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	viper.Set("hive-url", srv.URL)
	viper.Set("hive-token-file", tokenFile)
	var cfg flowDaemon.ServerConfig
	viaPylon, err := injectWakeController(&cfg, "svc", nil)
	if err != nil {
		t.Fatal(err)
	}
	wc, ok := cfg.AgentWaker.(*hiveinfra.WakeClient)
	if !ok || viaPylon {
		t.Fatalf("waker = %T", cfg.AgentWaker)
	}
	res, err := wc.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "agent-a"})
	if err != nil || res.Status != domain.WakeStatusWaking {
		t.Fatalf("res %+v err %v", res, err)
	}
	if auth != "Bearer hive-key" || path != "/v1/agents/agent-a/wake" {
		t.Fatalf("auth %q path %s", auth, path)
	}
	if cfg.AgentWakeSpecs == nil {
		t.Fatal("no source of wake specs")
	}
	if _, _ = cfg.AgentWakeSpecs.GetAgentWakeSpec(context.Background(), "agent-a"); auth != "Bearer hive-key" || path != "/v1/agents/agent-a/wake-spec" {
		t.Fatalf("wake spec: auth %q path %s", auth, path)
	}

	viper.Set("hive-token-file", "")
	if _, err := injectWakeController(&cfg, "svc", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AgentWaker.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "a"}); err != nil || auth != "Bearer svc" {
		t.Fatalf("service token fallback: auth %q err %v", auth, err)
	}
}

func TestInjectWakeControllerHiveMTLS(t *testing.T) {
	resetWakeViper(t)
	dir := t.TempDir()
	certFile, keyFile := writeSelfSigned(t, dir)
	var auth string
	var peerCerts int
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, peerCerts = r.Header.Get("Authorization"), len(r.TLS.PeerCertificates)
		_, _ = io.WriteString(w, `{"status":"already_running"}`)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	viper.Set("hive-url", srv.URL)
	viper.Set("hive-client-cert", certFile)
	viper.Set("hive-client-key", keyFile)
	viper.Set("hive-ca-cert", caFile)
	var cfg flowDaemon.ServerConfig
	if _, err := injectWakeController(&cfg, "svc", nil); err != nil {
		t.Fatal(err)
	}
	res, err := cfg.AgentWaker.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "a"})
	if err != nil || res.Status != domain.WakeStatusAlreadyRunning {
		t.Fatalf("res %+v err %v", res, err)
	}
	if auth != "" || peerCerts != 1 {
		t.Fatalf("auth %q (no token under mTLS), peer certs %d", auth, peerCerts)
	}

	viper.Set("hive-client-key", "")
	if _, err := injectWakeController(&cfg, "svc", nil); err == nil {
		t.Fatal("cert without key accepted")
	}
}

func writeSelfSigned(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "flow"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := filepath.Join(dir, "client.pem"), filepath.Join(dir, "client-key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}
