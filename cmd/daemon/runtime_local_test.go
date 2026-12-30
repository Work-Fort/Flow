// SPDX-License-Identifier: Apache-2.0

//go:build !e2e

package daemon

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/config"
	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/docker"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// inject runs injectWorkerRuntime with the daemon's real defaults and env.
func inject(t *testing.T, env map[string]string) (flowDaemon.ServerConfig, error) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	for k, v := range env {
		t.Setenv(k, v)
	}
	config.InitViper()
	NewCmd()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := flowDaemon.ServerConfig{Store: store, Health: flowDaemon.NewHealthService()}
	access, err := resolveNexusAccess("")
	if err != nil {
		return cfg, err
	}
	if err := injectNexusSettings(&cfg, access); err != nil {
		return cfg, err
	}
	if err := injectWorkerRuntime(&cfg, access, nil); err != nil {
		return cfg, err
	}
	seed, err := cfg.NexusRuntime.Seed()
	if err != nil {
		return cfg, err
	}
	cfg.NexusRuntime.Gate.Set(domain.SeedNexusOrigins(seed, access.uses))
	cfg.NexusRuntime.Configure(seed)
	return cfg, nil
}

func localEnv(t *testing.T, extra map[string]string) map[string]string {
	env := map[string]string{
		"FLOW_WORKER_RUNTIME":        "local",
		"FLOW_LOCAL_ENGINE_SOCKET":   filepath.Join(t.TempDir(), "absent.sock"),
		"FLOW_LOCAL_FLOW_KEY_SCOPES": "agent-operations",
	}
	maps.Copy(env, extra)
	return env
}

func TestWorkerRuntimeSelection(t *testing.T) {
	const nexusURL = "http://127.0.0.1:1"

	// Without a node, workers wait for one: the runtime settings can add it.
	for _, env := range []map[string]string{nil, {"FLOW_WORKER_RUNTIME": "nexus"}} {
		cfg, err := inject(t, env)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cfg.Workers.SpawnWorker(t.Context(), domain.WorkerSpec{WorkItemID: "wi_1", MasterDrive: "m", SecretsDrive: "s"}); !errors.Is(err, domain.ErrRuntimeUnavailable) {
			t.Errorf("unconfigured: %v", err)
		}
	}
	for _, rt := range []string{"", "nexus"} {
		cfg, err := inject(t, map[string]string{"FLOW_WORKER_RUNTIME": rt, "FLOW_NEXUS_URL": nexusURL})
		if _, ok := cfg.Workers.(*nexus.Driver); err != nil || !ok {
			t.Errorf("runtime %q with a nexus url: workers %T, %v", rt, cfg.Workers, err)
		}
	}
}

func TestWorkerRuntimeErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"unknown":             {map[string]string{"FLOW_WORKER_RUNTIME": "podman"}, "invalid --worker-runtime"},
		"local and nexus":     {localEnv(t, map[string]string{"FLOW_NEXUS_URLS": "http://127.0.0.1:1"}), "conflicts"},
		"no flow scopes":      {localEnv(t, map[string]string{"FLOW_LOCAL_FLOW_KEY_SCOPES": " "}), "without explicit scopes"},
		"no hive scopes":      {localEnv(t, map[string]string{"FLOW_LOCAL_HIVE_URL": "http://hive", "FLOW_LOCAL_HIVE_ADMIN_KEY": "k"}), "without explicit scopes"},
		"hive scopes, no key": {localEnv(t, map[string]string{"FLOW_LOCAL_HIVE_URL": "http://hive", "FLOW_LOCAL_HIVE_KEY_SCOPES": "s"}), "needs an admin key"},
		"admin key, no url":   {localEnv(t, map[string]string{"FLOW_LOCAL_COMBINE_ADMIN_KEY": "k", "FLOW_LOCAL_COMBINE_KEY_SCOPES": "s"}), "base URL"},
		"no workers allowed":  {localEnv(t, map[string]string{"FLOW_LOCAL_MAX_WORKERS": "0"}), "max workers"},
		"relative keeper dir": {localEnv(t, map[string]string{"FLOW_LOCAL_AUTH_KEEPER_DIR": "auth-keeper"}), "--local-auth-keeper-dir"},
		"relative login dir":  {localEnv(t, map[string]string{"FLOW_LOCAL_LOGIN_KEEPER_DIR": "login"}), "--local-login-keeper-dir"},
		"same keeper folders": {localEnv(t, map[string]string{"FLOW_LOCAL_AUTH_KEEPER_DIR": "/srv/k", "FLOW_LOCAL_LOGIN_KEEPER_DIR": "/srv/k"}), "separate folders"},
		"login in auth":       {localEnv(t, map[string]string{"FLOW_LOCAL_AUTH_KEEPER_DIR": "/srv/k", "FLOW_LOCAL_LOGIN_KEEPER_DIR": "/srv/k/login"}), "separate folders"},
		"auth in login":       {localEnv(t, map[string]string{"FLOW_LOCAL_AUTH_KEEPER_DIR": "/srv/k/auth", "FLOW_LOCAL_LOGIN_KEEPER_DIR": "/srv/k"}), "separate folders"},
		"bad resource limit":  {map[string]string{"FLOW_WORKER_RESOURCE_PROJECTS": "drive:a=pylon"}, "not a project ID"},
		"bad limit, local":    {localEnv(t, map[string]string{"FLOW_WORKER_RESOURCE_PROJECTS": "a=prj_a"}), "--worker-resource-projects"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := inject(t, tc.env); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLocalRuntimeDefaults(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "admin")
	if err := os.WriteFile(keyFile, []byte("sfk_admin"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := inject(t, localEnv(t, map[string]string{
		"FLOW_LOCAL_WORKER_IMAGE":            "adjutant",
		"FLOW_LOCAL_NATIVE_WORKER_IMAGE":     "adjutant-native",
		"FLOW_LOCAL_FLOW_URL":                "http://flow:17200",
		"FLOW_LOCAL_SHARKFIN_URL":            "http://sharkfin:16000",
		"FLOW_LOCAL_SHARKFIN_ADMIN_KEY_FILE": keyFile,
		"FLOW_LOCAL_SHARKFIN_KEY_SCOPES":     "agent-build",
		"FLOW_LOCAL_AUTH_KEEPER_DIR":         "/srv/auth-keeper",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if drv, ok := cfg.Workers.(*docker.Driver); !ok || !drv.UsesAccounts() || cfg.Runtime != nil {
		t.Errorf("workers %T, runtime %T", cfg.Workers, cfg.Runtime)
	}
	d := cfg.WorkerDefaults
	if d.Image != "adjutant" || d.NetworkID != "workfort-local" || d.WorkerSizing != (domain.WorkerSizing{Cores: 2, MemoryGiB: 4}) {
		t.Errorf("defaults = %+v", d)
	}
	if p := d.AgentProviders; p == nil || p.APIImage != "adjutant-native" || p.CredentialsFile {
		t.Errorf("agent providers = %+v", p)
	}
	if want := map[string]string{"FLOW_URL": "http://flow:17200", "SHARKFIN_URL": "http://sharkfin:16000"}; !maps.Equal(d.Env, want) {
		t.Errorf("env = %v", d.Env)
	}
}

// Each keeper folder works without the other, and names that only share a
// prefix are separate folders.
func TestLocalRuntimeKeeperDirs(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"auth only":       {"FLOW_LOCAL_AUTH_KEEPER_DIR": "/srv/keeper"},
		"login only":      {"FLOW_LOCAL_LOGIN_KEEPER_DIR": "/srv/keeper"},
		"both":            {"FLOW_LOCAL_AUTH_KEEPER_DIR": "/srv/keeper", "FLOW_LOCAL_LOGIN_KEEPER_DIR": "/srv/keeper2"},
		"siblings of one": {"FLOW_LOCAL_AUTH_KEEPER_DIR": "/srv/a/keeper", "FLOW_LOCAL_LOGIN_KEEPER_DIR": "/srv/a/login"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := inject(t, localEnv(t, env))
			if drv, ok := cfg.Workers.(*docker.Driver); err != nil || !ok || !drv.UsesAccounts() {
				t.Errorf("workers %T, %v", cfg.Workers, err)
			}
		})
	}
}

func TestLocalRuntimeNativeImage(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want string
	}{
		"native":         {map[string]string{"FLOW_LOCAL_NATIVE_WORKER_IMAGE": "adjutant-native"}, "adjutant-native"},
		"legacy":         {map[string]string{"FLOW_LOCAL_OPENAI_WORKER_IMAGE": "adjutant-openai"}, "adjutant-openai"},
		"native wins":    {map[string]string{"FLOW_LOCAL_NATIVE_WORKER_IMAGE": "adjutant-native", "FLOW_LOCAL_OPENAI_WORKER_IMAGE": "adjutant-openai"}, "adjutant-native"},
		"blank native":   {map[string]string{"FLOW_LOCAL_NATIVE_WORKER_IMAGE": " ", "FLOW_LOCAL_OPENAI_WORKER_IMAGE": "adjutant-openai"}, "adjutant-openai"},
		"neither is set": {map[string]string{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"FLOW_LOCAL_WORKER_IMAGE": "adjutant"}
			maps.Copy(env, tc.env)
			cfg, err := inject(t, localEnv(t, env))
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.WorkerDefaults.AgentProviders.APIImage; got != tc.want {
				t.Errorf("APIImage = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWorkerResourceProjects(t *testing.T) {
	cfg, err := inject(t, map[string]string{"FLOW_NEXUS_URL": "http://127.0.0.1:1", "FLOW_WORKER_RESOURCE_PROJECTS": "share:media=prj_a"})
	if err != nil {
		t.Fatal(err)
	}
	media := domain.WorkerResourceRef{Kind: domain.WorkerResourceShare, Name: "media"}
	if p := cfg.WorkerDefaults.ResourceProjects; !p.Lists(media, "prj_a") || p.Lists(media, "prj_b") {
		t.Errorf("projects = %v", p)
	}
	spec := domain.WorkerSpec{WorkItemID: "wi_1", MasterDrive: "m", SecretsDrive: "s", Shares: []string{"media"}}
	if _, err := cfg.Workers.SpawnWorker(t.Context(), spec); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("a start without resources: %v", err)
	}
	if cfg, err := inject(t, map[string]string{"FLOW_NEXUS_URL": "http://127.0.0.1:1", "FLOW_WORKER_RESOURCE_PROJECTS": ""}); err != nil || cfg.WorkerDefaults.ResourceProjects != nil {
		t.Errorf("unset: %+v, %v", cfg.WorkerDefaults.ResourceProjects, err)
	}
	// A YAML list must not be read as "not set".
	viper.Set(workerResourcesKey, []any{"share:media=prj_a"})
	if _, err := workerResources(); err == nil {
		t.Error("a list was accepted")
	}
}
