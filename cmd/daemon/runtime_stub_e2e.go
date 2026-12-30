// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package daemon

import (
	"os"
	"strings"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/infra/runtime/stub"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// injectStubRuntime is compiled only in e2e builds. It reads
// FLOW_E2E_RUNTIME_STUB to allow per-test opt-in without a
// permanent production backdoor.
func injectStubRuntime(cfg *flowDaemon.ServerConfig) {
	if os.Getenv("FLOW_E2E_RUNTIME_STUB") == "1" {
		cfg.Runtime = stub.New()
	}
	// Ephemeral workers against a test's fake Nexus nodes (comma-separated).
	if urls := os.Getenv("FLOW_E2E_WORKER_NEXUS_URL"); urls != "" {
		resources, _ := workerResources() // injectWorkerRuntime reports the error
		drv := nexus.New(nexus.Config{Gate: cfg.NexusRuntime.Gate})
		cfg.Workers = drv
		onNexusSettings(cfg, func(s domain.NexusSettings) { drv.Configure(s.URLs, s.VMImage) })
		cfg.WorkerDefaults = workflow.WorkerDefaults{ResourceProjects: resources}
	}
}

// overrideNexusSeed makes the test's nodes the ones of the first start, with nothing
// else for the workers.
func overrideNexusSeed(s *domain.NexusSettings) {
	if urls := os.Getenv("FLOW_E2E_WORKER_NEXUS_URL"); urls != "" {
		s.URLs, s.VMImage, s.Network, s.WorkerShares = strings.Split(urls, ","), "e2e-worker", "", nil
	}
}

// injectNexusRuntime is a no-op in e2e builds — the stub injector
// above is the only writer of cfg.Runtime when the e2e tag is set.
// E2E tests that need a real Nexus driver build without the e2e
// tag (or use the dedicated nexus_driver_test.go scenarios that
// drive the production binary).
func injectNexusRuntime(_ *flowDaemon.ServerConfig, _ nexusAccess) error { return nil }
