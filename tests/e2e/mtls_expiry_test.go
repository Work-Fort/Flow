// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestDaemon_MTLSCertificateExpiry opens connections to the mTLS listener, from
// full and resumed handshakes, and checks that none of them outlives the client
// certificate. It covers Flow's side of an expiry only: no other service, no
// replacement of a host.
func TestDaemon_MTLSCertificateExpiry(t *testing.T) {
	dir := t.TempDir()
	ca, caKey, caPath := writeE2ETestCA(t, dir, "root")
	srvCert, srvKey := writeE2ESignedCert(t, dir, "srv", ca, caKey, "127.0.0.1", nil, []net.IP{net.IPv4(127, 0, 0, 1)}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	polPath := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{"flow": [{"project": "*", "principals": ["agent-mtls", "alice"], "capabilities": ["*"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(polPath), harness.WithEnvMTLS(harness.MTLSOpts{
		CertFile: srvCert, KeyFile: srvKey, ClientCAFile: caPath, SANSuffix: ".agents.example.internal",
	}))
	defer env.Cleanup(t)
	alice := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("u1", "alice", "Alice", "user"))
	var inst struct {
		ID string `json:"id"`
	}
	if st, body, err := alice.PostJSON("/v1/instances", map[string]any{"template_id": "tpl_builtin_human_action", "team_id": "t", "name": "asks"}, &inst); err != nil || st != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", st, body, err)
	}

	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	clientCert := func(name string, end time.Time) tls.Certificate {
		t.Helper()
		certPath, keyPath := writeE2ESignedCertUntil(t, dir, name, ca, caKey, "ignored", []string{"agent-mtls.agents.example.internal"}, nil, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, end)
		pair, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}
	sessions := tls.NewLRUClientSessionCache(0)
	tlsConfig := func(cert tls.Certificate, resume bool) *tls.Config {
		cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: "127.0.0.1", Certificates: []tls.Certificate{cert}}
		if resume {
			cfg.ClientSessionCache = sessions
		}
		return cfg
	}
	newClient := func(cert tls.Certificate, resume bool) *http.Client {
		tr := &http.Transport{TLSClientConfig: tlsConfig(cert, resume)}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr, Timeout: 20 * time.Second}
	}
	do := func(c *http.Client, method, path string, body io.Reader) (*http.Response, bool, error) {
		reused := false
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { reused = i.Reused }})
		req, err := http.NewRequestWithContext(ctx, method, env.Daemon.MTLSBaseURL()+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.Do(req)
		return resp, reused, err
	}
	const templates = "/v1/templates"

	// Certificates have a resolution of one second.
	end := time.Now().Add(9 * time.Second).Truncate(time.Second)
	leaf := clientCert("short", end)

	// This connection only makes the session that the others resume.
	seed, _, err := do(newClient(leaf, true), http.MethodGet, templates, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, seed.Body)
	_ = seed.Body.Close()

	type open struct {
		name   string
		kept   *http.Client
		ws     *harness.WSClient
		events io.ReadCloser
	}
	var conns []open
	for _, resume := range []bool{false, true} {
		o := open{name: "full handshake", kept: newClient(leaf, resume)}
		if resume {
			o.name = "resumed"
		}
		resp, _, err := do(o.kept, http.MethodGet, templates, nil)
		if err != nil {
			t.Fatalf("%s: %v", o.name, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.TLS.DidResume != resume {
			t.Fatalf("%s: %d, resumed: %v", o.name, resp.StatusCode, resp.TLS.DidResume)
		}

		conn, err := tls.Dial("tcp", strings.TrimPrefix(env.Daemon.MTLSBaseURL(), "https://"), tlsConfig(leaf, resume))
		if err != nil {
			t.Fatalf("%s: %v", o.name, err)
		}
		if got := conn.ConnectionState().DidResume; got != resume {
			t.Fatalf("%s: the stream's connection resumed: %v", o.name, got)
		}
		if o.ws, _, err = harness.UpgradeWS(conn, "127.0.0.1", "/v1/notifications/subscribe", "", nil); err != nil {
			t.Fatalf("%s: subscribe: %v", o.name, err)
		}
		defer o.ws.Close()
		wantBadge(t, readFrame(t, o.ws), 0)

		events, _, err := do(newClient(leaf, resume), http.MethodGet, "/v1/instances/"+inst.ID+"/events", nil)
		if err != nil {
			t.Fatalf("%s: events: %v", o.name, err)
		}
		defer events.Body.Close()
		o.events = events.Body
		if line, err := bufio.NewReader(events.Body).ReadString('\n'); err != nil || events.StatusCode != http.StatusOK || events.TLS.DidResume != resume {
			t.Fatalf("%s: events: %d, resumed: %v, %q, %v", o.name, events.StatusCode, events.TLS.DidResume, line, err)
		}
		conns = append(conns, o)
	}

	// A write that starts in time and gets its body too late changes nothing.
	bodyR, bodyW := io.Pipe()
	defer bodyW.Close()
	lateStatus := make(chan int, 1)
	lateClient := newClient(leaf, false)
	time.Sleep(time.Until(end.Add(-time.Second)))
	go func() {
		resp, _, err := do(lateClient, http.MethodPost, "/v1/instances", bodyR)
		if err != nil {
			lateStatus <- 0
			return
		}
		_ = resp.Body.Close()
		lateStatus <- resp.StatusCode
	}()
	if _, err := io.WriteString(bodyW, `{"template_id":"tpl_builtin_human_action",`); err != nil {
		t.Fatal(err)
	}

	onTime := func(name string) {
		t.Helper()
		if late := time.Since(end); late < 0 || late > 3*time.Second {
			t.Errorf("%s ended %s after the certificate", name, late)
		}
	}
	for _, o := range conns {
		for {
			_, err := o.ws.ReadText(15 * time.Second)
			if err == nil {
				continue // a ping
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				t.Errorf("%s: the notification stream stays open", o.name)
			}
			break
		}
		onTime(o.name + ": the notification stream")
		_, _ = io.Copy(io.Discard, o.events)
		onTime(o.name + ": the event stream")

		resp, reused, err := do(o.kept, http.MethodGet, templates, nil)
		if err != nil {
			t.Fatalf("%s: %v", o.name, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !reused || resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), "client certificate expired") {
			t.Errorf("%s: after expiry: reused %v, %d %s", o.name, reused, resp.StatusCode, body)
		}
	}

	_, _ = io.WriteString(bodyW, `"team_id":"t","name":"too-late"}`)
	_ = bodyW.Close()
	if st := <-lateStatus; st != 0 && st < 400 {
		t.Errorf("a write finished after expiry: %d", st)
	}
	if st, body, err := alice.GetJSON("/v1/instances", nil); err != nil || st != http.StatusOK || !strings.Contains(string(body), inst.ID) || strings.Contains(string(body), "too-late") {
		t.Errorf("instances: %d %s %v", st, body, err)
	}

	// The expired session isn't resumed: the client must show a certificate
	// again, and the old one is refused.
	if resp, _, err := do(newClient(leaf, true), http.MethodGet, templates, nil); err == nil {
		_ = resp.Body.Close()
		t.Errorf("a new connection with the expired certificate: %d", resp.StatusCode)
	}
	// In TLS 1.3 the refusal arrives after the client's handshake, so it races
	// with the first request and the HTTP client may report another error. A
	// connection that only reads always gets the alert.
	refused, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", strings.TrimPrefix(env.Daemon.MTLSBaseURL(), "https://"), tlsConfig(leaf, true))
	if err != nil {
		t.Fatal(err)
	}
	defer refused.Close()
	if refused.ConnectionState().DidResume {
		t.Error("the expired session was resumed")
	}
	_ = refused.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := refused.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "expired certificate") {
		t.Errorf("the expired certificate wasn't refused as expired: %v", err)
	}
	resp, _, err := do(newClient(clientCert("renewed", time.Now().Add(time.Hour)), true), http.MethodGet, templates, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.TLS.DidResume {
		t.Errorf("a renewed certificate with the old session: %d, resumed: %v", resp.StatusCode, resp.TLS.DidResume)
	}
}
