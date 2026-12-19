// SPDX-License-Identifier: Apache-2.0

//go:build !e2e

package daemon

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// splitCSV splits a comma-separated flag into trimmed, non-empty values.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// injectStubRuntime is a no-op in production builds — the e2e build
// tag overrides this with the env-gated stub injector.
func injectStubRuntime(_ *flowDaemon.ServerConfig) {}

// defaultNexusWorkerEnv returns a fresh base env for Nexus worker VMs. A
// worker's work drive is a clone of a Lead's live <project>-state drive, so
// transcripts and Allot cursors stay in per-VM /tmp dirs instead of the
// cloned /state ones: the worker never re-scans historical Lead transcripts
// or leaves dead cursor paths behind. CLAUDE_CONFIG_DIR is deliberately not
// set: Adjutant exports only the active provider's dir. Instance runtime.env
// overrides these.
func defaultNexusWorkerEnv() map[string]string {
	return map[string]string{
		"ADJUTANT_CLAUDE_CONFIG_DIR": "/tmp/claude",
		"ADJUTANT_GEMINI_DIR":        "/tmp/gemini",
		"ALLOT_STATE_DIR":            "/tmp/allot-state",
	}
}

// injectNexusRuntime constructs the Nexus RuntimeDriver when one or more Nexus
// endpoints (or --nexus-config-dir) are configured. When empty, cfg.Runtime
// remains nil and /v1/runtime/_diag/* returns 503 (operator opt-in).
func injectNexusRuntime(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	if cfg.Runtime != nil {
		return nil // already populated
	}

	rawURLs := []string{
		viper.GetString("nexus-url"),
		viper.GetString("nexus-urls"),
	}
	configDir := strings.TrimSpace(viper.GetString("nexus-config-dir"))
	tokenFile := strings.TrimSpace(viper.GetString("nexus-token-file"))
	explicitToken := strings.TrimSpace(viper.GetString("nexus-token"))

	hasExplicitEndpoint := false
	for _, u := range rawURLs {
		if strings.TrimSpace(u) != "" {
			hasExplicitEndpoint = true
			break
		}
	}
	if !hasExplicitEndpoint && configDir == "" {
		log.Info("nexus runtime driver disabled (no --nexus-url or --nexus-urls)")
		return nil
	}

	urls, resolvedToken, err := nexus.ResolveCredentials(rawURLs, explicitToken, tokenFile, configDir)
	if err != nil {
		return err
	}
	if len(urls) == 0 {
		log.Info("nexus runtime driver disabled (no nexus daemon URLs resolved)")
		return nil
	}
	ncfg := nexus.Config{
		BaseURLs:       urls,
		TokenFile:      tokenFile,
		ClientCertFile: strings.TrimSpace(viper.GetString("nexus-client-cert")),
		ClientKeyFile:  strings.TrimSpace(viper.GetString("nexus-client-key")),
		CACertFile:     strings.TrimSpace(viper.GetString("nexus-ca-cert")),
		VMImage:        strings.TrimSpace(viper.GetString("nexus-vm-image")),
	}
	ncfg.ServiceToken = nexus.ResolveBearer(resolvedToken, serviceToken, ncfg.MTLSEnabled())

	sizing := domain.WorkerSizing{
		Cores:          viper.GetInt("nexus-vm-cores"),
		MemoryGiB:      viper.GetInt("nexus-vm-memory-gib"),
		RootSize:       strings.TrimSpace(viper.GetString("nexus-vm-root-size")),
		IdleTimeoutSec: viper.GetInt("nexus-vm-idle-timeout-sec"),
		MaxDurationSec: viper.GetInt("nexus-vm-max-duration-sec"),
	}
	if err := sizing.Validate(); err != nil {
		return fmt.Errorf("--nexus-vm-* flags: %w", err)
	}

	if ncfg.Resources, err = workerResources(); err != nil {
		return err
	}
	drv, err := nexus.NewStrict(ncfg)
	if err != nil {
		return err
	}
	cfg.Runtime = drv
	cfg.Workers = drv
	cfg.WorkerDefaults = workflow.WorkerDefaults{
		Image:  ncfg.VMImage,
		Shares: splitCSV(viper.GetString("nexus-worker-shares")),
		Env:    defaultNexusWorkerEnv(),

		Resources:    ncfg.Resources,
		NetworkID:    strings.TrimSpace(viper.GetString("nexus-network")),
		WorkerSizing: sizing,
	}
	log.Info("nexus runtime driver enabled", "urls", urls, "mtls", ncfg.MTLSEnabled(), "bearer", ncfg.ServiceToken != "" || tokenFile != "",
		"worker_image", ncfg.VMImage, "worker_shares", cfg.WorkerDefaults.Shares,
		"worker_network", cfg.WorkerDefaults.NetworkID, "worker_resources_limited", ncfg.Resources != nil)
	return nil
}
