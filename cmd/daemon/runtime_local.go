// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"cmp"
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
// path below each service's base URL that serves /v1/api-keys. sendRuntime is
// for services whose mint requests take the worker's runtime.
var localKeyServices = []struct {
	name, apiPath string
	sendRuntime   bool
}{
	{name: "sharkfin", apiPath: "/api"},
	{name: "hive", sendRuntime: true},
	{name: "combine", apiPath: "/api"},
}

func viperTrimmed(key string) string { return strings.TrimSpace(viper.GetString(key)) }

// injectWorkerRuntime sets up the runtime chosen by --worker-runtime. stored
// holds the settings of a local-mode seed, or nil.
func injectWorkerRuntime(cfg *flowDaemon.ServerConfig, serviceToken string, stored *domain.LocalSettings) error {
	nexusConfigured := viperTrimmed("nexus-url") != "" || viperTrimmed("nexus-urls") != "" || viperTrimmed("nexus-config-dir") != ""

	// Checked for every runtime, so that a mistake never goes unnoticed.
	resources, err := workerResources()
	if err != nil {
		return err
	}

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
		if resources != nil {
			log.Warn("--" + workerResourcesKey + " has no effect: local workers have no Nexus shares or drives")
		}
		return injectLocalRuntime(cfg, stored)
	default:
		return fmt.Errorf("invalid --worker-runtime %q (want nexus, local or empty)", rt)
	}
}

// injectLocalRuntime configures ephemeral workers on a local Docker or Podman
// engine. Pooled agents (cfg.Runtime) are not supported in this mode.
func injectLocalRuntime(cfg *flowDaemon.ServerConfig, stored *domain.LocalSettings) error {
	minters, err := localKeyMinters(cfg.Store, stored)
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
		AuthKeeperDir:        viperTrimmed("local-auth-keeper-dir"),
		LoginKeeperDir:       viperTrimmed("local-login-keeper-dir"),
	}
	drv, err := docker.New(dcfg)
	if err != nil {
		return fmt.Errorf("--local-* flags: %w", err)
	}
	cfg.Workers = drv
	// --local-openai-worker-image is a deprecated fallback until every
	// deployment sets --local-native-worker-image.
	apiImage := viperTrimmed("local-native-worker-image")
	if apiImage == "" {
		apiImage = viperTrimmed("local-openai-worker-image")
	}
	cfg.WorkerDefaults = workflow.WorkerDefaults{
		Image:        dcfg.Image,
		Env:          localWorkerEnv(stored),
		NetworkID:    dcfg.Network,
		WorkerSizing: sizing,
		AgentProviders: &workflow.AgentProviderConfig{
			APIImage:        apiImage,
			CredentialsFile: dcfg.ModelCredentialsFile != "",
			SeededWorkers:   seededWorkers(stored),
		},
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
				return flowDaemon.CheckResult{Severity: flowDaemon.SeverityWarning, Message: "the container engine does not answer", Err: err}
			}
			return flowDaemon.CheckResult{Severity: flowDaemon.SeverityOK}
		})
	}
	services := make([]string, 0, len(minters))
	for _, m := range minters {
		services = append(services, m.Service())
	}
	log.Info("local worker runtime enabled", "socket", dcfg.SocketPath, "network", dcfg.Network, "image", dcfg.Image, "native_image", cfg.WorkerDefaults.AgentProviders.APIImage,
		"max_workers", dcfg.MaxWorkers, "key_services", services, "auth_keeper_dir", dcfg.AuthKeeperDir, "login_keeper_dir", dcfg.LoginKeeperDir)
	return nil
}

// localKeyMinters builds Flow's own minter plus one for every service with a
// --local-<service>-url and admin key, or else a seeded peer.
func localKeyMinters(store domain.APIKeyStore, stored *domain.LocalSettings) ([]docker.KeyMinter, error) {
	flowScopes := splitList(viper.GetString("local-flow-key-scopes"))
	if len(flowScopes) == 0 && stored != nil {
		flowScopes = []string{domain.LocalWorkerRole}
	}
	flow, err := docker.NewFlowKeyMinter(store, flowScopes)
	if err != nil {
		return nil, fmt.Errorf("--local-flow-key-scopes: %w", err)
	}
	minters := []docker.KeyMinter{flow}
	for _, svc := range localKeyServices {
		if p, ok := storedPeer(stored, svc.name); ok {
			m, err := docker.NewHTTPKeyMinter(docker.HTTPKeyMinterConfig{
				Service: svc.name, BaseURL: p.BaseURL, AdminKey: p.AdminKey.Reveal(), Scopes: p.WorkerScopes, SendRuntime: svc.sendRuntime,
			})
			if err != nil {
				return nil, fmt.Errorf("seeded peer: %w", err)
			}
			minters = append(minters, m)
			continue
		}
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
			SendRuntime:  svc.sendRuntime,
		})
		if err != nil {
			return nil, fmt.Errorf("--%s-* flags: %w", prefix, err)
		}
		minters = append(minters, m)
	}
	return minters, nil
}

// localWorkerEnv tells workers where the services are. --local-*-url flags win
// over the seed, which does not say where Flow itself is: there, it defaults to
// its service name on the container network.
func localWorkerEnv(stored *domain.LocalSettings) map[string]string {
	env := map[string]string{}
	set := func(name, seeded string) {
		if u := cmp.Or(viperTrimmed("local-"+name+"-url"), seeded); u != "" {
			env[strings.ToUpper(name)+"_URL"] = u
		}
	}
	flowURL := ""
	if stored != nil {
		flowURL = fmt.Sprintf("http://flow:%d", viper.GetInt("port"))
	}
	set("flow", flowURL)
	for _, svc := range localKeyServices {
		seeded := ""
		if stored != nil {
			if p, ok := stored.Peers[svc.name]; ok {
				seeded = peerRootURL(p, svc.apiPath)
			}
		}
		set(svc.name, seeded)
	}
	return env
}

func seededWorkers(stored *domain.LocalSettings) []string {
	if stored == nil {
		return nil
	}
	return stored.Workers
}
