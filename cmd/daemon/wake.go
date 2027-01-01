// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"fmt"

	"github.com/charmbracelet/log"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/pendingwakes"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
)

// wakeKeys are the flags of the Wake Controller.
var wakeKeys = []string{"wake-controller", "wake-cooldown", "wake-max-age", "wake-max-hold"}

func addWakeFlags(flags *pflag.FlagSet) {
	flags.Bool("wake-controller", true, "Start sleeping persistent agents when they are mentioned (Sharkfin wake events) or have a queued wake (schedules, waiting work, POST /v1/wakes; Hive in cluster mode, the container engine with --worker-runtime=local)."+onlySeeds)
	flags.Duration("wake-cooldown", wakecontroller.DefaultCooldown, "How long after waking an agent further mentions of it start no new wake")
	flags.Duration("wake-max-age", pendingwakes.DefaultMaxAge, "How long Flow keeps trying to wake an agent whose wake was refused")
	flags.Duration("wake-max-hold", pendingwakes.DefaultMaxHold, "How long new workers wait for an agent that cannot be woken for lack of capacity; the wake is tried on after that")
}

// injectWakeController picks the Wake Controller's waker, whether or not it is on:
// the runtime settings can switch it on later. It runs after
// injectWorkerRuntime: in local mode the container engine wakes agents, and
// creates missing agent containers from their Hive wake specs; in
// cluster mode Hive does, at --hive-url (with the --hive-* credentials) or
// else where Pylon finds it; viaPylon then tells that peers.Config.Connect has to add
// the waker.
func injectWakeController(cfg *flowDaemon.ServerConfig, serviceToken string, stored *domain.LocalSettings) (viaPylon bool, err error) {
	cfg.WakeCooldown = viper.GetDuration("wake-cooldown")
	cfg.WakeMaxAge = viper.GetDuration("wake-max-age")
	cfg.WakeMaxHold = viper.GetDuration("wake-max-hold")
	if cfg.WakeCooldown < 0 {
		return false, errors.New("--wake-cooldown must not be negative")
	}
	if cfg.WakeMaxAge < 0 || cfg.WakeMaxHold < 0 {
		return false, errors.New("--wake-max-age and --wake-max-hold must not be negative")
	}
	if viperTrimmed("worker-runtime") == workerRuntimeLocal {
		if _, ok := cfg.Workers.(domain.AgentRuntime); !ok {
			log.Warn("wake controller: the local worker runtime cannot wake agents")
			return false, nil
		}
		specs, err := localWakeSpecSource(serviceToken, stored)
		if err != nil {
			return false, err
		}
		cfg.LocalAgentWake, cfg.AgentWakeSpecs = true, specs
		return false, nil
	}
	hiveCfg, err := serviceClientConfig("hive", serviceToken)
	if err != nil {
		return false, err
	}
	if hiveCfg.BaseURL == "" {
		return true, nil
	}
	wc, err := hiveinfra.NewWakeClient(hiveCfg)
	if err != nil {
		return false, fmt.Errorf("init hive wake client: %w", err)
	}
	specs, err := hiveinfra.NewWakeSpecClient(hiveCfg)
	if err != nil {
		return false, fmt.Errorf("init hive wake spec client: %w", err)
	}
	cfg.AgentWaker, cfg.AgentWakeSpecs = wc, specs
	return false, nil
}

// localWakeSpecSource reads wake specs from the Hive at --hive-url (with the
// --hive-* credentials) or else the seeded Hive peer. Without either it is nil,
// and the Hive that Pylon finds, if any, is used.
func localWakeSpecSource(serviceToken string, stored *domain.LocalSettings) (domain.AgentWakeSpecSource, error) {
	hiveCfg, err := localHiveConfig(serviceToken, stored)
	if err != nil || hiveCfg.BaseURL == "" {
		return nil, err
	}
	c, err := hiveinfra.NewWakeSpecClient(hiveCfg)
	if err != nil {
		return nil, fmt.Errorf("init hive wake spec client: %w", err)
	}
	return c, nil
}
