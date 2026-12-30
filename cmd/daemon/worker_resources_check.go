// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// DryRunWorkerResources reports what a daemon of this version, started with args
// and the present environment and config file, would refuse the workers in snap.
// It opens no database and starts nothing; it only asks Nexus and Hive.
func DryRunWorkerResources(ctx context.Context, args []string, snap workflow.WorkerResourceSnapshot) (*workflow.WorkerResourceReport, []*domain.WorkerResource, error) {
	cmd := NewCmd() // binds its flags to the settings that are read below
	if err := cmd.ParseFlags(args); err != nil {
		return nil, nil, fmt.Errorf("daemon flags: %w", err)
	}
	if rest := cmd.Flags().Args(); len(rest) > 0 {
		return nil, nil, fmt.Errorf("daemon flags: unexpected argument %q", rest[0])
	}
	if viperTrimmed("worker-runtime") == workerRuntimeLocal {
		return nil, nil, fmt.Errorf("local workers use no Nexus shares or drives, so there is nothing to check")
	}
	serviceToken, err := resolveServiceToken()
	if err != nil {
		return nil, nil, err
	}
	var cfg flowDaemon.ServerConfig
	access, err := resolveNexusAccess(serviceToken)
	if err != nil {
		return nil, nil, err
	}
	if err := injectNexusSettings(&cfg, access); err != nil {
		return nil, nil, err
	}
	injectStubRuntime(&cfg)
	if err := injectWorkerRuntime(&cfg, access, nil); err != nil {
		return nil, nil, err
	}
	// Without a database, the flags count, as at the first start on one.
	set, err := nexusSeed()
	if err != nil {
		return nil, nil, err
	}
	cfg.NexusRuntime.Gate.Set(domain.SeedNexusOrigins(set, access.uses))
	cfg.NexusRuntime.Configure(set)
	cfg.WorkerDefaults.Image, cfg.WorkerDefaults.Shares, cfg.WorkerDefaults.NetworkID = set.VMImage, set.WorkerShares, set.Network
	if err := injectRouting(&cfg, serviceToken, nil); err != nil {
		return nil, nil, err
	}
	return workflow.DryRunWorkerResources(ctx, snap, cfg.Workers, cfg.WorkerDefaults)
}
