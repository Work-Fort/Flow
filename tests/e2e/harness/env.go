// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"cmp"
	"os"
	"testing"
)

// EnvOption configures harness.NewEnv.
type EnvOption func(*envCfg)

type envCfg struct {
	backend     string // "sqlite" (default) or "postgres"
	stubRuntime bool
	nexusURL    string
	policyFile  string
	mtls        *MTLSOpts
	extraArgs   []string
	daemonEnv   []string
}

// WithBackend selects the daemon's storage backend.
func WithBackend(b string) EnvOption {
	return func(c *envCfg) { c.backend = b }
}

// WithStubRuntimeEnv injects stub.Driver as the daemon's RuntimeDriver.
func WithStubRuntimeEnv() EnvOption {
	return func(c *envCfg) { c.stubRuntime = true }
}

// WithNexusURL wires the Flow daemon's --nexus-url flag so the
// production NexusDriver activates and binds /v1/runtime/_diag/*.
func WithNexusURL(url string) EnvOption {
	return func(c *envCfg) { c.nexusURL = url }
}

// WithEnvPolicyFile passes --policy-file to the daemon.
func WithEnvPolicyFile(path string) EnvOption {
	return func(c *envCfg) { c.policyFile = path }
}

// WithEnvMTLS enables the dedicated TLS 1.3 mTLS listener on the daemon.
func WithEnvMTLS(opts MTLSOpts) EnvOption {
	return func(c *envCfg) { c.mtls = &opts }
}

// WithEnvDaemonEnv adds KEY=value entries to the daemon's environment.
func WithEnvDaemonEnv(kv ...string) EnvOption {
	return func(c *envCfg) { c.daemonEnv = append(c.daemonEnv, kv...) }
}

// WithEnvExtraArgs passes extra CLI arguments to the Flow daemon.
func WithEnvExtraArgs(args ...string) EnvOption {
	return func(c *envCfg) { c.extraArgs = append(c.extraArgs, args...) }
}

var defaultBackend = cmp.Or(os.Getenv("FLOW_E2E_BACKEND"), "sqlite")

// DefaultBackend returns the backend used when NewEnv is called without
// WithBackend: FLOW_E2E_BACKEND, or sqlite when that is unset.
func DefaultBackend() string { return defaultBackend }

// SetDefaultBackend overrides DefaultBackend. Wired from main_test.go's
// -backend flag.
func SetDefaultBackend(b string) { defaultBackend = b }

// Env is the all-in-one harness construction.
type Env struct {
	Daemon       *Daemon
	JWKS         *JWKSStub
	Hive         *FakeHive
	Sharkfin     *FakeSharkfin
	stopPylon    func()
	stopHive     func()
	stopSharkfin func()
}

// NewEnv stands up the OIDC/JWKS stub, Pylon stub, fake Hive, fake Sharkfin,
// then spawns the daemon pointed at all of them. Calls t.Fatal on failure.
func NewEnv(t testing.TB, opts ...EnvOption) *Env {
	t.Helper()

	cfg := &envCfg{backend: defaultBackend}
	for _, o := range opts {
		o(cfg)
	}

	binary := os.Getenv("FLOW_BINARY")
	if binary == "" {
		binary = "../../build/flow"
	}

	jwks := StartJWKSStub()

	hive := NewFakeHive()
	hiveBase, stopHive := hive.Start()

	sharkfin := NewFakeSharkfin()
	sharkfinBase, stopSharkfin := sharkfin.Start()

	pylonServices := []PylonService{
		{Name: "hive", BaseURL: hiveBase, Label: "Hive", Route: "/hive"},
		{Name: "sharkfin", BaseURL: sharkfinBase, Label: "Sharkfin", Route: "/sharkfin"},
	}
	pylonAddr, stopPylon := StartPylonStub(pylonServices)

	var daemonOpts []DaemonOption
	if cfg.stubRuntime {
		daemonOpts = append(daemonOpts, WithStubRuntime())
	}
	if cfg.nexusURL != "" {
		daemonOpts = append(daemonOpts, withNexusDaemonURL(cfg.nexusURL))
	}
	if cfg.policyFile != "" {
		daemonOpts = append(daemonOpts, WithPolicyFile(cfg.policyFile))
	}
	if cfg.mtls != nil {
		daemonOpts = append(daemonOpts, WithMTLS(*cfg.mtls))
	}
	if len(cfg.daemonEnv) > 0 {
		daemonOpts = append(daemonOpts, WithDaemonEnv(cfg.daemonEnv...))
	}
	if len(cfg.extraArgs) > 0 {
		daemonOpts = append(daemonOpts, WithExtraArgs(cfg.extraArgs...))
	}
	if cfg.backend == "postgres" {
		dsn := os.Getenv("FLOW_E2E_PG_DSN")
		if dsn == "" {
			dsn = "postgres://postgres@127.0.0.1/flow_test?sslmode=disable"
		}
		daemonOpts = append(daemonOpts, WithDB(dsn))
	}

	d, err := StartDaemon(t, binary, pylonAddr, jwks.Addr, jwks.SignJWT, daemonOpts...)
	if err != nil {
		stopSharkfin()
		stopHive()
		stopPylon()
		jwks.Stop()
		t.Fatalf("start daemon: %v", err)
	}

	return &Env{
		Daemon: d, JWKS: jwks, Hive: hive, Sharkfin: sharkfin,
		stopPylon:    stopPylon,
		stopHive:     stopHive,
		stopSharkfin: stopSharkfin,
	}
}

// StopSharkfin takes the fake Sharkfin down, like an outage.
func (e *Env) StopSharkfin() {
	if e.stopSharkfin != nil {
		e.stopSharkfin()
		e.stopSharkfin = nil
	}
}

// Cleanup stops everything in reverse order. Idempotent.
func (e *Env) Cleanup(t testing.TB) {
	t.Helper()
	if e.Daemon != nil {
		e.Daemon.Stop(t)
		e.Daemon = nil
	}
	if e.stopSharkfin != nil {
		e.stopSharkfin()
		e.stopSharkfin = nil
	}
	if e.stopHive != nil {
		e.stopHive()
		e.stopHive = nil
	}
	if e.stopPylon != nil {
		e.stopPylon()
		e.stopPylon = nil
	}
	if e.JWKS != nil {
		e.JWKS.Stop()
		e.JWKS = nil
	}
}
