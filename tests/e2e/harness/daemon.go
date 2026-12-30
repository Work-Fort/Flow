// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"bytes"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// MTLSOpts configures the daemon's optional dedicated TLS 1.3 mTLS listener.
type MTLSOpts struct {
	CertFile     string
	KeyFile      string
	ClientCAFile string
	SANSuffix    string
}

// daemonCfg captures the per-spawn configuration. Tests build it via
// DaemonOption helpers.
type daemonCfg struct {
	pylonAddr      string
	oidcAddr       string
	webhookBaseURL string
	dbDSN          string
	stubRuntime    bool
	env            []string
	nexusURL       string
	botKeysDir     string
	policyFile     string
	mtls           *MTLSOpts
	extraArgs      []string
}

type DaemonOption func(*daemonCfg)

func WithWebhookBaseURL(u string) DaemonOption {
	return func(c *daemonCfg) { c.webhookBaseURL = u }
}

func WithDB(dsn string) DaemonOption {
	return func(c *daemonCfg) { c.dbDSN = dsn }
}

func WithStubRuntime() DaemonOption {
	return func(c *daemonCfg) { c.stubRuntime = true }
}

func WithBotKeysDir(dir string) DaemonOption {
	return func(c *daemonCfg) { c.botKeysDir = dir }
}

func WithPolicyFile(path string) DaemonOption {
	return func(c *daemonCfg) { c.policyFile = path }
}

func WithMTLS(opts MTLSOpts) DaemonOption {
	return func(c *daemonCfg) { c.mtls = &opts }
}

// WithDaemonEnv adds KEY=value entries to the daemon's environment.
func WithDaemonEnv(kv ...string) DaemonOption {
	return func(c *daemonCfg) { c.env = append(c.env, kv...) }
}

// WithExtraArgs appends additional CLI arguments to the spawned daemon. A --db
// among them replaces WithDB and FLOW_DB, and that database isn't reset.
func WithExtraArgs(args ...string) DaemonOption {
	return func(c *daemonCfg) { c.extraArgs = append(c.extraArgs, args...) }
}

// withNexusDaemonURL wires the Flow daemon's --nexus-url flag so the
// production NexusDriver activates and binds /v1/runtime/_diag/*.
func withNexusDaemonURL(u string) DaemonOption {
	return func(c *daemonCfg) { c.nexusURL = u }
}

// Daemon represents a spawned flow daemon subprocess.
type Daemon struct {
	cmd        *exec.Cmd
	binary     string
	addr       string
	mtlsAddr   string
	xdgDir     string
	botKeysDir string
	stdoutFile *os.File // temp file backing stdout (listener lines); read at Stop time
	stderrFile *os.File // temp file backing stderr (structured logs); read at Stop time
	signJWT    func(id, username, displayName, userType string) string
}

// StartDaemon spawns a flow daemon subprocess wired to in-process fakes.
func StartDaemon(
	t testing.TB,
	binary, pylonAddr, oidcAddr string,
	signJWT func(id, username, displayName, userType string) string,
	opts ...DaemonOption,
) (*Daemon, error) {
	t.Helper()

	cfg := &daemonCfg{
		pylonAddr: pylonAddr,
		oidcAddr:  oidcAddr,
	}
	for _, o := range opts {
		o(cfg)
	}

	xdgDir, err := os.MkdirTemp("", "flow-e2e-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}

	addr, err := reservePort(t)
	if err != nil {
		os.RemoveAll(xdgDir)
		return nil, err
	}
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)

	args := []string{
		"daemon",
		"--bind", host,
		"--port", strconv.Itoa(port),
		"--oidc-issuer", "http://" + oidcAddr,
		"--oidc-client-id", "flow",
		"--pylon-url", "http://" + pylonAddr,
	}
	if cfg.webhookBaseURL != "" {
		args = append(args, "--webhook-base-url", cfg.webhookBaseURL)
	}
	if cfg.nexusURL != "" {
		args = append(args, "--nexus-url", cfg.nexusURL)
	}
	if cfg.policyFile != "" {
		args = append(args, "--policy-file", cfg.policyFile)
	}
	var mtlsAddr string
	if cfg.mtls != nil {
		mtlsAddr, err = reservePort(t)
		if err != nil {
			os.RemoveAll(xdgDir)
			return nil, err
		}
		args = append(args,
			"--mtls-addr", mtlsAddr,
			"--mtls-cert", cfg.mtls.CertFile,
			"--mtls-key", cfg.mtls.KeyFile,
			"--mtls-client-ca", cfg.mtls.ClientCAFile,
		)
		if cfg.mtls.SANSuffix != "" {
			args = append(args, "--mtls-san-suffix", cfg.mtls.SANSuffix)
		}
	}

	botKeysDir := cfg.botKeysDir
	if botKeysDir == "" {
		botKeysDir = xdgDir + "/state/bot-keys"
	}
	args = append(args, "--bot-keys-dir", botKeysDir)

	// A database named in the extra arguments belongs to the test: it is neither
	// overridden nor reset.
	dsn := cfg.dbDSN
	if dsn == "" {
		dsn = os.Getenv("FLOW_DB")
	}
	if dsn != "" && !hasDBArg(cfg.extraArgs) {
		args = append(args, "--db", dsn)
		if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
			if err := resetPostgres(dsn); err != nil {
				os.RemoveAll(xdgDir)
				return nil, fmt.Errorf("reset postgres: %w", err)
			}
		}
	}
	args = append(args, cfg.extraArgs...)

	stdoutFile, err := os.CreateTemp("", "flow-e2e-stdout-*")
	if err != nil {
		os.RemoveAll(xdgDir)
		return nil, fmt.Errorf("create stdout temp file: %w", err)
	}
	stderrFile, err := os.CreateTemp("", "flow-e2e-stderr-*")
	if err != nil {
		stdoutFile.Close()
		os.Remove(stdoutFile.Name())
		os.RemoveAll(xdgDir)
		return nil, fmt.Errorf("create stderr temp file: %w", err)
	}

	cmd := exec.Command(binary, args...)
	cmd.Env = append(os.Environ(),
		"XDG_CONFIG_HOME="+xdgDir+"/config",
		"XDG_STATE_HOME="+xdgDir+"/state",
		"FLOW_SERVICE_TOKEN=harness-service-token",
		// Renewer cadence overrides so the agent_pool e2e test observes
		// a renew within its 2-second poll window.
		"FLOW_LEASE_RENEWER_INTERVAL=100ms",
		"FLOW_LEASE_TTL=2s",
	)
	if cfg.stubRuntime {
		cmd.Env = append(cmd.Env, "FLOW_E2E_RUNTIME_STUB=1")
	}
	cmd.Env = append(cmd.Env, cfg.env...)
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 10 * time.Second

	if err := cmd.Start(); err != nil {
		closeAndRemove(stdoutFile)
		closeAndRemove(stderrFile)
		os.RemoveAll(xdgDir)
		return nil, fmt.Errorf("start daemon: %w", err)
	}

	d := &Daemon{
		cmd: cmd, binary: binary, addr: addr, mtlsAddr: mtlsAddr, xdgDir: xdgDir,
		botKeysDir: botKeysDir,
		stdoutFile: stdoutFile, stderrFile: stderrFile, signJWT: signJWT,
	}

	if err := waitReady(addr, 30*time.Second); err != nil {
		d.kill()
		return nil, err
	}
	return d, nil
}

func (d *Daemon) Addr() string        { return d.addr }
func (d *Daemon) BaseURL() string     { return "http://" + d.addr }
func (d *Daemon) MTLSBaseURL() string { return "https://" + d.mtlsAddr }
func (d *Daemon) BotKeysDir() string  { return d.botKeysDir }
func (d *Daemon) Binary() string      { return d.binary }
func (d *Daemon) PID() int            { return d.cmd.Process.Pid }

// Logs returns everything the daemon (including restarts) has written to
// stderr so far: its structured JSON logs and any runtime diagnostics.
func (d *Daemon) Logs() []byte {
	if d.stderrFile == nil {
		return nil
	}
	b, _ := os.ReadFile(d.stderrFile.Name())
	return b
}

// Stdout returns everything the daemon has written to stdout so far
// (the listener startup lines).
func (d *Daemon) Stdout() []byte {
	if d.stdoutFile == nil {
		return nil
	}
	b, _ := os.ReadFile(d.stdoutFile.Name())
	return b
}

func closeAndRemove(f *os.File) {
	if f != nil {
		f.Close()
		os.Remove(f.Name())
	}
}

// SignJWT mints a 1-hour token signed by the OIDC stub's key.
func (d *Daemon) SignJWT(id, username, displayName, userType string) string {
	return d.signJWT(id, username, displayName, userType)
}

// LogText returns what the daemon has logged so far (stdout and stderr).
func (d *Daemon) LogText() string {
	var out []byte
	for _, f := range []*os.File{d.stdoutFile, d.stderrFile} {
		if f == nil {
			continue
		}
		if b, err := os.ReadFile(f.Name()); err == nil {
			out = append(out, b...)
		}
	}
	return string(out)
}

// Stop sends SIGTERM to the daemon's process group, waits up to 5s,
// then SIGKILLs the group. Cleans tempdir.
func (d *Daemon) Stop(t testing.TB) {
	t.Helper()
	if d.cmd.Process != nil {
		pgid := d.cmd.Process.Pid
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		done := make(chan error, 1)
		go func() { done <- d.cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Log("daemon did not exit after SIGTERM, killing group")
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			<-done
		}
	}

	stdoutBytes, stderrBytes := d.Stdout(), d.Logs()
	closeAndRemove(d.stdoutFile)
	closeAndRemove(d.stderrFile)

	if t.Failed() && len(stdoutBytes) > 0 {
		t.Logf("daemon stdout:\n%s", stdoutBytes)
	}
	if t.Failed() && len(stderrBytes) > 0 {
		t.Logf("daemon stderr:\n%s", stderrBytes)
	}
	os.RemoveAll(d.xdgDir)
	if bytes.Contains(stderrBytes, []byte("DATA RACE")) {
		t.Fatal("data race detected in daemon (see stderr above)")
	}
}

func (d *Daemon) kill() {
	if d.cmd.Process != nil {
		pgid := d.cmd.Process.Pid
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		d.cmd.Wait()
	}
	closeAndRemove(d.stdoutFile)
	closeAndRemove(d.stderrFile)
	os.RemoveAll(d.xdgDir)
}

func waitReady(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	url := "http://" + addr + "/v1/health"
	client := &http.Client{Timeout: 200 * time.Millisecond}
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not become ready on %s within %s", addr, timeout)
}

// hasDBArg reports whether args choose the daemon's database.
func hasDBArg(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return a == "--db" || strings.HasPrefix(a, "--db=")
	})
}

func resetPostgres(dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer db.Close()
	if _, err := db.Exec("DROP SCHEMA public CASCADE"); err != nil {
		return fmt.Errorf("drop schema: %w", err)
	}
	if _, err := db.Exec("CREATE SCHEMA public"); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	return nil
}

// AddEnv adds KEY=VALUE pairs to the environment from the next Restart on.
func (d *Daemon) AddEnv(kv ...string) { d.cmd.Env = append(slices.Clone(d.cmd.Env), kv...) }

// Restart kills the daemon without a chance to clean up and starts it again
// with the same arguments, environment and database, plus extraArgs.
func (d *Daemon) Restart(t testing.TB, extraArgs ...string) {
	t.Helper()
	old := d.cmd
	_ = syscall.Kill(-old.Process.Pid, syscall.SIGKILL)
	_ = old.Wait()

	cmd := exec.Command(old.Path, slices.Concat(old.Args[1:], extraArgs)...)
	cmd.Env, cmd.Stdout, cmd.Stderr = old.Env, old.Stdout, old.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = old.WaitDelay
	if err := cmd.Start(); err != nil {
		t.Fatalf("restart daemon: %v", err)
	}
	d.cmd = cmd
	if err := waitReady(d.addr, 30*time.Second); err != nil {
		t.Fatalf("restart daemon: %v", err)
	}
}
