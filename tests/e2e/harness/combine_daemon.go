// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"bytes"
	"cmp"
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
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// CombineDaemon is a real Combine, run from the binary that COMBINE_BINARY names
// (default: build/combine, which mise run e2e installs).
type CombineDaemon struct {
	DataDir string
	idp     *JWKSStub
	addr    string
	log     *os.File
	cmd     *exec.Cmd
}

// StartCombine starts a Combine with its own data, database and login, which has
// the user root as an admin, and stops it when the test ends.
func StartCombine(t testing.TB, env ...string) *CombineDaemon {
	t.Helper()
	d := &CombineDaemon{DataDir: t.TempDir(), idp: StartJWKSStub()}
	t.Cleanup(d.idp.Stop)
	d.addr = ReservePort(t)
	// Settings of the machine that runs the tests, such as credentials for a real
	// Combine, must not get in.
	base := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "COMBINE_") })
	base = append(base,
		"COMBINE_DATA_PATH="+d.DataDir,
		"XDG_STATE_HOME="+t.TempDir(),
		"COMBINE_SSH_LISTEN_ADDR="+ReservePort(t),
		"COMBINE_HTTP_LISTEN_ADDR="+d.addr,
		"COMBINE_HTTP_PUBLIC_URL="+d.BaseURL(),
		"COMBINE_STATS_ENABLED=false",
		"COMBINE_TESTRUN=true",
		"COMBINE_OIDC_ISSUER="+d.idp.Issuer(),
		"COMBINE_OIDC_CLIENT_ID=combine",
		"COMBINE_BOOTSTRAP_ADMINS=root",
	)
	if DefaultBackend() == "postgres" {
		base = append(base, "COMBINE_DB_DRIVER=postgres", "COMBINE_DB_DATA_SOURCE="+newPostgresDB(t))
	}
	var err error
	if d.log, err = os.Create(filepath.Join(t.TempDir(), "combine.log")); err != nil {
		t.Fatal(err)
	}
	d.cmd = exec.Command(cmp.Or(os.Getenv("COMBINE_BINARY"), "../../build/combine"), "serve")
	d.cmd.Env = append(base, env...)
	d.start(t)
	t.Cleanup(func() {
		d.stop()
		out, _ := os.ReadFile(d.log.Name())
		d.log.Close()
		if t.Failed() {
			t.Logf("combine log:\n%s", out[max(0, len(out)-20000):])
		}
		if bytes.Contains(out, []byte("DATA RACE")) {
			t.Error("data race in combine")
		}
	})
	return d
}

func (d *CombineDaemon) start(t testing.TB) {
	t.Helper()
	d.cmd.Stdout, d.cmd.Stderr = d.log, d.log
	d.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	d.cmd.WaitDelay = 10 * time.Second
	if err := d.cmd.Start(); err != nil {
		t.Fatalf("start combine: %v (run the tests with mise run e2e, or set COMBINE_BINARY)", err)
	}
	if err := waitReady(d.addr, 30*time.Second); err != nil {
		out, _ := os.ReadFile(d.log.Name())
		d.stop()
		t.Fatalf("combine: %v\n%s", err, out)
	}
}

func (d *CombineDaemon) stop() {
	_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = d.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
}

// Restart stops the daemon and starts it on the same data and addresses.
func (d *CombineDaemon) Restart(t testing.TB) {
	t.Helper()
	d.stop()
	old := d.cmd
	d.cmd = exec.Command(old.Path, old.Args[1:]...)
	d.cmd.Env = old.Env
	d.start(t)
}

func (d *CombineDaemon) BaseURL() string { return "http://" + d.addr }

// Token signs name in.
func (d *CombineDaemon) Token(name string) string {
	return d.idp.SignJWTForAudience("id-"+name, name, "combine", nil)
}

// ReservePort returns a loopback address that stays free for a server of the test.
func ReservePort(t testing.TB) string {
	t.Helper()
	addr, err := reservePort(t)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// CA is a throwaway certificate authority.
type CA struct {
	File string
	dir  string
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// NewCA creates a CA whose files last as long as the test.
func NewCA(t testing.TB) *CA {
	t.Helper()
	ca := &CA{dir: t.TempDir()}
	ca.File, _ = ca.issue(t, "ca")
	return ca
}

// Issue returns the certificate of name for clients and for a server on 127.0.0.1.
func (ca *CA) Issue(t testing.TB, name string) (certFile, keyFile string) {
	t.Helper()
	certFile, keyFile = ca.files(name)
	if _, err := os.Stat(certFile); err == nil {
		return certFile, keyFile // a daemon may be using it
	}
	return ca.issue(t, name)
}

func (ca *CA) files(name string) (certFile, keyFile string) {
	return filepath.Join(ca.dir, name+".crt"), filepath.Join(ca.dir, name+".key")
}

func (ca *CA) issue(t testing.TB, name string) (certFile, keyFile string) {
	t.Helper()
	fail := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	fail(err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	fail(err)
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	parent, signer := ca.cert, ca.key
	if parent == nil {
		tmpl.KeyUsage, tmpl.ExtKeyUsage, tmpl.IPAddresses = x509.KeyUsageCertSign, nil, nil
		tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
		parent, signer = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	fail(err)
	if ca.cert == nil {
		ca.key = key
		ca.cert, err = x509.ParseCertificate(der)
		fail(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	fail(err)
	certFile, keyFile = ca.files(name)
	fail(os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	fail(os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
	return certFile, keyFile
}

// TLSConfig is for a client or server that shows the certificate of name and
// trusts only this CA.
func (ca *CA) TLSConfig(t testing.TB, name string) *tls.Config {
	t.Helper()
	certFile, keyFile := ca.Issue(t, name)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}, RootCAs: pool}
}

// GitUpstream is an empty Git repository that a Combine can publish to over HTTPS.
type GitUpstream struct {
	URL, Dir string
	mu       sync.Mutex
	pushes   int
}

// NewGitUpstream serves a repository with a certificate of ca.
func NewGitUpstream(t testing.TB, ca *CA) *GitUpstream {
	t.Helper()
	root := t.TempDir()
	u := &GitUpstream{Dir: filepath.Join(root, "upstream.git")}
	for _, args := range [][]string{{"init", "-q", "--bare", "-b", "main", u.Dir}, {"-C", u.Dir, "config", "http.receivepack", "true"}} {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), gitEnv...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  append([]string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}, gitEnv...),
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			u.mu.Lock()
			u.pushes++
			u.mu.Unlock()
		}
		backend.ServeHTTP(w, r)
	}))
	srv.TLS = ca.TLSConfig(t, "upstream")
	srv.StartTLS()
	t.Cleanup(srv.Close)
	u.URL = srv.URL + "/upstream.git"
	return u
}

// Pushes returns how many pushes arrived over HTTPS.
func (u *GitUpstream) Pushes() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.pushes
}
