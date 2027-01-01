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

// injectStubRuntime is a no-op in production builds — the e2e build
// tag overrides this with the env-gated stub injector.
func injectStubRuntime(_ *flowDaemon.ServerConfig) {}

// overrideNexusSeed is for e2e builds only.
func overrideNexusSeed(_ *domain.NexusSettings) {}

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

// injectNexusRuntime constructs the Nexus RuntimeDriver. Its nodes and image come from
// the runtime settings; without a node it starts nothing.
func injectNexusRuntime(cfg *flowDaemon.ServerConfig, access nexusAccess) error {
	if cfg.Runtime != nil {
		return nil // already populated
	}
	ncfg := nexus.Config{
		ServiceToken: access.workerToken, TokenFile: access.workerTokenFile,
		ClientCertFile: access.tls.ClientCertFile, ClientKeyFile: access.tls.ClientKeyFile, CACertFile: access.tls.CACertFile,
		Gate: cfg.NexusRuntime.Gate,
	}
	sizing := domain.WorkerSizing{
		Cores:          viper.GetInt("nexus-vm-cores"),
		MemoryGiB:      viper.GetInt("nexus-vm-memory-gib"),
		RootSize:       strings.TrimSpace(viper.GetString("nexus-vm-root-size")),
		IdleTimeoutSec: viper.GetInt("nexus-vm-idle-timeout-sec"),
	}
	if _, err := workerTimeoutSeed(); err != nil { // also when it was stored long ago
		return err
	}
	if err := sizing.Validate(); err != nil {
		return fmt.Errorf("--nexus-vm-* flags: %w", err)
	}

	resourceProjects, err := workerResources()
	if err != nil {
		return err
	}
	drv, err := nexus.NewStrict(ncfg)
	if err != nil {
		return err
	}
	cfg.Runtime = drv
	cfg.Workers = drv
	onNexusSettings(cfg, func(s domain.NexusSettings) { drv.Configure(s.URLs, s.VMImage) })
	// The image, the shares and the network are runtime settings.
	cfg.WorkerDefaults = workflow.WorkerDefaults{Env: defaultNexusWorkerEnv(), ResourceProjects: resourceProjects, WorkerSizing: sizing}
	log.Info("nexus runtime driver ready", "mtls", ncfg.MTLSEnabled(), "bearer", ncfg.ServiceToken != "" || ncfg.TokenFile != "")
	return nil
}
