// SPDX-License-Identifier: GPL-2.0-only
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
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestMultiNode_FailoverAndAffinity(t *testing.T) {
	var hitsA, hitsB []string
	nodeA := fakeNexus(t, map[string]http.HandlerFunc{
		"POST /v1/drives": func(w http.ResponseWriter, r *http.Request) {
			hitsA = append(hitsA, "POST /v1/drives")
			http.Error(w, "vm/drive mode disabled", http.StatusNotFound)
		},
		"POST /v1/vms": func(w http.ResponseWriter, r *http.Request) {
			hitsA = append(hitsA, "POST /v1/vms")
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		},
	})
	nodeB := fakeNexus(t, map[string]http.HandlerFunc{
		"POST /v1/drives": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "POST /v1/drives")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintln(w, `{"id":"d_master_b"}`)
		},
		"POST /v1/drives/clone": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "POST /v1/drives/clone")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintln(w, `{"id":"d_work_b"}`)
		},
		"POST /v1/vms": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "POST /v1/vms")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintln(w, `{"id":"vm_b"}`)
		},
		"POST /v1/drives/d_creds_b/attach": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "attach-creds")
			w.WriteHeader(http.StatusOK)
		},
		"POST /v1/drives/d_work_b/attach": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "attach-work")
			w.WriteHeader(http.StatusOK)
		},
		"POST /v1/vms/vm_b/start": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "start")
			w.WriteHeader(http.StatusNoContent)
		},
		"GET /v1/vms/vm_b": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "get-vm")
			fmt.Fprintln(w, `{"id":"vm_b","state":"running"}`)
		},
		"POST /v1/vms/vm_b/stop": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "stop")
			w.WriteHeader(http.StatusNoContent)
		},
		"DELETE /v1/vms/vm_b": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "delete-vm")
			w.WriteHeader(http.StatusNoContent)
		},
		"DELETE /v1/drives/d_work_b": func(w http.ResponseWriter, r *http.Request) {
			hitsB = append(hitsB, "delete-work")
			w.WriteHeader(http.StatusNoContent)
		},
	})

	d := New(Config{BaseURLs: []string{nodeA, nodeB}})
	ctx := context.Background()

	if err := d.RefreshProjectMaster(ctx, "flow", "main"); err != nil {
		t.Fatalf("RefreshProjectMaster: %v", err)
	}
	master := d.GetProjectMasterRef("flow")
	if master.Node != nodeB {
		t.Fatalf("master.Node = %q, want %q", master.Node, nodeB)
	}

	work, err := d.CloneWorkItemVolume(ctx, master, "wi-1")
	if err != nil {
		t.Fatalf("CloneWorkItemVolume: %v", err)
	}
	if work.Node != nodeB {
		t.Fatalf("work.Node = %q, want %q", work.Node, nodeB)
	}

	creds := domain.VolumeRef{Kind: VolumeKind, ID: "d_creds_b", Node: nodeB}
	h, err := d.StartAgentRuntime(ctx, "agent-1", creds, work)
	if err != nil {
		t.Fatalf("StartAgentRuntime: %v", err)
	}
	if h.Node != nodeB {
		t.Fatalf("handle.Node = %q, want %q", h.Node, nodeB)
	}

	// Simulate fresh caller carrying only handle.Node (no in-memory map).
	dFresh := New(Config{BaseURLs: []string{nodeA, nodeB}})
	alive, err := dFresh.IsRuntimeAlive(ctx, h)
	if err != nil || !alive {
		t.Fatalf("IsRuntimeAlive = (%v, %v), want (true, nil)", alive, err)
	}
	if err := dFresh.StopAgentRuntime(ctx, h); err != nil {
		t.Fatalf("StopAgentRuntime: %v", err)
	}
	if err := dFresh.DeleteVolume(ctx, work); err != nil {
		t.Fatalf("DeleteVolume: %v", err)
	}

	if len(hitsA) != 1 || len(hitsB) == 0 {
		t.Fatalf("expected nodeA probed once for master only (affinity kept remaining calls on nodeB); hitsA=%v hitsB=%v", hitsA, hitsB)
	}
}

func TestMultiNode_UnpinnedStartFailoverAndAllDisabled(t *testing.T) {
	downURL := "http://127.0.0.1:1"
	disabledURL := fakeNexus(t, map[string]http.HandlerFunc{
		"POST /v1/vms": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "vm-enabled=false", http.StatusNotFound)
		},
	})
	healthyURL := fakeNexus(t, map[string]http.HandlerFunc{
		"POST /v1/vms": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintln(w, `{"id":"vm_ok"}`)
		},
		"POST /v1/drives/c1/attach": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) },
		"POST /v1/drives/w1/attach": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) },
		"POST /v1/vms/vm_ok/start":  func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) },
	})

	d := New(Config{BaseURLs: []string{downURL, disabledURL, healthyURL}})
	h, err := d.StartAgentRuntime(context.Background(), "a1",
		domain.VolumeRef{Kind: VolumeKind, ID: "c1"},
		domain.VolumeRef{Kind: VolumeKind, ID: "w1"})
	if err != nil {
		t.Fatalf("StartAgentRuntime: %v", err)
	}
	if h.Node != healthyURL {
		t.Fatalf("handle.Node = %q, want %q", h.Node, healthyURL)
	}

	// All nodes unavailable/disabled -> domain.ErrRuntimeUnavailable.
	dNone := New(Config{BaseURLs: []string{downURL, disabledURL}})
	_, err = dNone.StartAgentRuntime(context.Background(), "a1",
		domain.VolumeRef{Kind: VolumeKind, ID: "c1"},
		domain.VolumeRef{Kind: VolumeKind, ID: "w1"})
	if !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("expected ErrRuntimeUnavailable, got %v", err)
	}

	// Cross-node drive mismatch rejected cleanly.
	_, err = d.StartAgentRuntime(context.Background(), "a1",
		domain.VolumeRef{Kind: VolumeKind, ID: "c1", Node: disabledURL},
		domain.VolumeRef{Kind: VolumeKind, ID: "w1", Node: healthyURL})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation on cross-node drives, got %v", err)
	}
}

func TestResolveCredentials_DotNexusDiscoveryAndTokenFile(t *testing.T) {
	dir := t.TempDir()
	nexusDir := filepath.Join(dir, ".nexus")
	idDir := filepath.Join(nexusDir, "identities")
	_ = os.MkdirAll(idDir, 0700)
	_ = os.WriteFile(filepath.Join(nexusDir, "config.yaml"), []byte("identity: agent-flow-test\ndaemons:\n  - http://node-2:8377\n  - http://node-1:8377\n"), 0600)
	_ = os.WriteFile(filepath.Join(idDir, "agent-flow-test"), []byte("nxk_from_discovery\n"), 0600)

	urls, tok, err := ResolveCredentials(nil, "", "", nexusDir)
	if err != nil {
		t.Fatalf("ResolveCredentials(configDir): %v", err)
	}
	if len(urls) != 2 || urls[0] != "http://node-2:8377" || tok != "nxk_from_discovery" {
		t.Fatalf("unexpected resolved creds: urls=%v tok=%q", urls, tok)
	}

	tokFile := filepath.Join(dir, "token")
	_ = os.WriteFile(tokFile, []byte("nxk_from_file_v1\n"), 0600)
	urls, tok, err = ResolveCredentials([]string{"http://explicit:8377"}, "ignored", tokFile, nexusDir)
	if err != nil {
		t.Fatalf("ResolveCredentials(tokenFile): %v", err)
	}
	if len(urls) != 1 || urls[0] != "http://explicit:8377" || tok != "nxk_from_file_v1" {
		t.Fatalf("unexpected precedence: urls=%v tok=%q", urls, tok)
	}

	// Driver dynamically reads rotated TokenFile.
	var gotTokens []string
	srvURL := fakeNexus(t, map[string]http.HandlerFunc{
		"GET /v1/vms/vm1": func(w http.ResponseWriter, r *http.Request) {
			gotTokens = append(gotTokens, r.Header.Get("Authorization"))
			fmt.Fprintln(w, `{"id":"vm1","state":"running"}`)
		},
	})
	d := New(Config{BaseURL: srvURL, TokenFile: tokFile})
	_, _ = d.IsRuntimeAlive(context.Background(), domain.RuntimeHandle{Kind: RuntimeHandleKind, ID: "vm1"})
	_ = os.WriteFile(tokFile, []byte("nxk_from_file_v2\n"), 0600)
	_, _ = d.IsRuntimeAlive(context.Background(), domain.RuntimeHandle{Kind: RuntimeHandleKind, ID: "vm1"})
	if len(gotTokens) != 2 || gotTokens[0] != "Bearer nxk_from_file_v1" || gotTokens[1] != "Bearer nxk_from_file_v2" {
		t.Fatalf("gotTokens = %v, want v1 then v2", gotTokens)
	}
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func makeTestCA(t *testing.T, cn string) testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create CA: %v", err)
	}
	parsed, _ := x509.ParseCertificate(der)
	return testCA{
		cert: parsed,
		key:  key,
		pem:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}
}

func makeLeafCert(t *testing.T, ca testCA, cn string, isServer bool) ([]byte, []byte, tls.Certificate) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	eku := x509.ExtKeyUsageClientAuth
	var ips []net.IP
	if isServer {
		eku = x509.ExtKeyUsageServerAuth
		ips = []net.IP{net.ParseIP("127.0.0.1")}
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		IPAddresses:  ips,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{eku},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatalf("create leaf: %v", err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	return certPEM, keyPEM, pair
}

func TestTLS13MTLSAndDynamicMultiRootCAReload(t *testing.T) {
	dir := t.TempDir()
	ca1 := makeTestCA(t, "ca-1")
	ca2 := makeTestCA(t, "ca-2")

	clientCertPEM, clientKeyPEM, _ := makeLeafCert(t, ca1, "agent-flow", false)
	_, _, srvPair1 := makeLeafCert(t, ca1, "localhost", true)
	_, _, srvPair2 := makeLeafCert(t, ca2, "localhost", true)

	clientCertFile := filepath.Join(dir, "client.crt")
	clientKeyFile := filepath.Join(dir, "client.key")
	caBundleFile := filepath.Join(dir, "ca.pem")
	_ = os.WriteFile(clientCertFile, clientCertPEM, 0600)
	_ = os.WriteFile(clientKeyFile, clientKeyPEM, 0600)
	_ = os.WriteFile(caBundleFile, ca1.pem, 0600)

	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(ca1.pem)

	var srvMu sync.RWMutex
	activeSrvCert := &srvPair1

	var tlsVersions []uint16
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/vms/vm_tls", func(w http.ResponseWriter, r *http.Request) {
		tlsVersions = append(tlsVersions, r.TLS.Version)
		fmt.Fprintln(w, `{"id":"vm_tls","state":"running"}`)
	})
	srvTLS := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  clientCAs,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			srvMu.RLock()
			defer srvMu.RUnlock()
			return activeSrvCert, nil
		},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	tlsLn := tls.NewListener(ln, srvTLS)
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(tlsLn) }()
	defer srv.Close()

	baseURL := "https://" + ln.Addr().String()
	d := New(Config{
		BaseURL:        baseURL,
		ClientCertFile: clientCertFile,
		ClientKeyFile:  clientKeyFile,
		CACertFile:     caBundleFile,
	})
	alive, err := d.IsRuntimeAlive(context.Background(), domain.RuntimeHandle{Kind: RuntimeHandleKind, ID: "vm_tls"})
	if err != nil || !alive {
		t.Fatalf("first TLS 1.3 mTLS request = (%v, %v)", alive, err)
	}

	// Switch server cert to CA2 (initially untrusted by client) and close idle conns.
	srvMu.Lock()
	activeSrvCert = &srvPair2
	srvMu.Unlock()
	d.http.CloseIdleConnections()

	if _, err := d.IsRuntimeAlive(context.Background(), domain.RuntimeHandle{Kind: RuntimeHandleKind, ID: "vm_tls"}); err == nil {
		t.Fatal("expected failure before CA2 added to client CA bundle")
	}

	// Append CA2 to multi-root CA bundle on disk with bumped mtime.
	multiRoot := append(append([]byte(nil), ca1.pem...), ca2.pem...)
	_ = os.WriteFile(caBundleFile, multiRoot, 0600)
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(caBundleFile, future, future)

	alive, err = d.IsRuntimeAlive(context.Background(), domain.RuntimeHandle{Kind: RuntimeHandleKind, ID: "vm_tls"})
	if err != nil || !alive {
		t.Fatalf("after dynamic multi-root CA reload = (%v, %v), want (true, nil)", alive, err)
	}
	for i, v := range tlsVersions {
		if v != tls.VersionTLS13 {
			t.Errorf("request %d TLS version = %x, want TLS 1.3 (%x)", i, v, tls.VersionTLS13)
		}
	}
}
