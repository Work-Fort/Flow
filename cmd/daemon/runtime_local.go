// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/docker"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// Values of --worker-runtime; empty selects Nexus when it is configured.
const (
	workerRuntimeNexus = "nexus"
	workerRuntimeLocal = "local"
)

const enginePingTimeout = 5 * time.Second

// localKeyServices are the HTTP services that issue per-worker keys, with the
// path below each service's base URL that serves /v1/api-keys.
var localKeyServices = []struct{ name, apiPath string }{
	{"sharkfin", "/api"},
	{"hive", ""},
	{"combine", "/api"},
}

func viperTrimmed(key string) string { return strings.TrimSpace(viper.GetString(key)) }

// injectWorkerRuntime sets up the runtime chosen by --worker-runtime.
func injectWorkerRuntime(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	nexusConfigured := viperTrimmed("nexus-url") != "" || viperTrimmed("nexus-urls") != "" || viperTrimmed("nexus-config-dir") != ""

	switch rt := viperTrimmed("worker-runtime"); rt {
	case "":
		return injectNexusRuntime(cfg, serviceToken)
	case workerRuntimeNexus:
		if !nexusConfigured {
			return errors.New("--worker-runtime=nexus needs --nexus-url, --nexus-urls or --nexus-config-dir")
		}
		return injectNexusRuntime(cfg, serviceToken)
	case workerRuntimeLocal:
		if nexusConfigured {
			return errors.New("--worker-runtime=local conflicts with --nexus-url, --nexus-urls and --nexus-config-dir; configure only one runtime")
		}
		return injectLocalRuntime(cfg)
	default:
		return fmt.Errorf("invalid --worker-runtime %q (want nexus, local or empty)", rt)
	}
}

// injectLocalRuntime configures ephemeral workers on a local Docker or Podman
// engine. Pooled agents (cfg.Runtime) are not supported in this mode.
func injectLocalRuntime(cfg *flowDaemon.ServerConfig) error {
	minters, err := localKeyMinters(cfg.Store)
	if err != nil {
		return err
	}
	sizing := domain.WorkerSizing{
		Cores:     viper.GetInt("local-worker-cores"),
		MemoryGiB: viper.GetInt("local-worker-memory-gib"),
	}
	dcfg := docker.Config{
		SocketPath:           viperTrimmed("local-engine-socket"),
		Network:              viperTrimmed("local-network"),
		Image:                viperTrimmed("local-worker-image"),
		ToolsVolume:          viperTrimmed("local-tools-volume"),
		ToolsMount:           viperTrimmed("local-tools-mount"),
		MaxWorkers:           viper.GetInt("local-max-workers"),
		Cores:                sizing.Cores,
		MemoryGiB:            sizing.MemoryGiB,
		Minters:              minters,
		ModelCredentialsFile: viperTrimmed("local-model-credentials-file"),
		ModelCredentialsPath: viperTrimmed("local-model-credentials-path"),
	}
	drv, err := docker.New(dcfg)
	if err != nil {
		return fmt.Errorf("--local-* flags: %w", err)
	}
	cfg.Workers = drv
	cfg.WorkerDefaults = workflow.WorkerDefaults{
		Image:        dcfg.Image,
		Env:          localWorkerEnv(),
		NetworkID:    dcfg.Network,
		WorkerSizing: sizing,
	}

	// Not fatal: the engine may start, or restart, after Flow.
	ping := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, enginePingTimeout)
		defer cancel()
		return drv.Ping(ctx)
	}
	if cfg.Health != nil {
		cfg.Health.RegisterPeriodicCheck("worker-engine", func(ctx context.Context) flowDaemon.CheckResult {
			if err := ping(ctx); err != nil {
				return flowDaemon.CheckResult{Severity: flowDaemon.SeverityWarning, Message: err.Error()}
			}
			return flowDaemon.CheckResult{Severity: flowDaemon.SeverityOK}
		})
	}
	services := make([]string, 0, len(minters))
	for _, m := range minters {
		services = append(services, m.Service())
	}
	log.Info("local worker runtime enabled", "socket", dcfg.SocketPath, "network", dcfg.Network, "image", dcfg.Image,
		"max_workers", dcfg.MaxWorkers, "key_services", services)
	return nil
}

// localKeyMinters builds Flow's own minter plus one for every service with a
// --local-<service>-url and admin key.
func localKeyMinters(store domain.APIKeyStore) ([]docker.KeyMinter, error) {
	flow, err := docker.NewFlowKeyMinter(store, splitList(viper.GetString("local-flow-key-scopes")))
	if err != nil {
		return nil, fmt.Errorf("--local-flow-key-scopes: %w", err)
	}
	minters := []docker.KeyMinter{flow}
	for _, svc := range localKeyServices {
		prefix := "local-" + svc.name
		baseURL := viperTrimmed(prefix + "-url")
		adminKey := viperTrimmed(prefix + "-admin-key")
		adminKeyFile := viperTrimmed(prefix + "-admin-key-file")
		scopes := splitList(viper.GetString(prefix + "-key-scopes"))
		if adminKey == "" && adminKeyFile == "" && len(scopes) == 0 {
			continue // the URL alone only tells workers where the service is
		}
		m, err := docker.NewHTTPKeyMinter(docker.HTTPKeyMinterConfig{
			Service:      svc.name,
			BaseURL:      strings.TrimRight(baseURL, "/") + svc.apiPath,
			AdminKey:     adminKey,
			AdminKeyFile: adminKeyFile,
			Scopes:       scopes,
		})
		if err != nil {
			return nil, fmt.Errorf("--%s-* flags: %w", prefix, err)
		}
		minters = append(minters, m)
	}
	return minters, nil
}

// localWorkerEnv tells workers where the services are.
func localWorkerEnv() map[string]string {
	env := map[string]string{}
	for _, name := range []string{"flow", "sharkfin", "hive", "combine"} {
		if u := viperTrimmed("local-" + name + "-url"); u != "" {
			env[strings.ToUpper(name)+"_URL"] = u
		}
	}
	return env
}
