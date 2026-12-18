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
	"github.com/Work-Fort/Flow/internal/wakecontroller"
)

// wakeKeys are the flags of the Wake Controller.
var wakeKeys = []string{"wake-controller", "wake-cooldown"}

func addWakeFlags(flags *pflag.FlagSet) {
	flags.Bool("wake-controller", true, "Wake persistent agents when they are mentioned while offline (Sharkfin wake events; Hive in cluster mode, the container engine with --worker-runtime=local)")
	flags.Duration("wake-cooldown", wakecontroller.DefaultCooldown, "How long after waking an agent further mentions of it start no new wake")
}

// injectWakeController picks the Wake Controller's waker. It runs after
// injectWorkerRuntime: in local mode the container engine wakes agents; in
// cluster mode Hive does, at --hive-url (with the --hive-* credentials) or
// else where Pylon finds it.
func injectWakeController(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	cfg.WakeController = viper.GetBool("wake-controller")
	cfg.WakeCooldown = viper.GetDuration("wake-cooldown")
	if !cfg.WakeController {
		return nil
	}
	if cfg.WakeCooldown < 0 {
		return errors.New("--wake-cooldown must not be negative")
	}
	if viperTrimmed("worker-runtime") == workerRuntimeLocal {
		waker, ok := cfg.Workers.(domain.AgentWaker)
		if !ok {
			log.Warn("wake controller: the local worker runtime cannot wake agents; disabled")
			return nil
		}
		cfg.AgentWaker = waker
		return nil
	}
	hiveCfg, err := serviceClientConfig("hive", serviceToken)
	if err != nil {
		return err
	}
	if hiveCfg.BaseURL == "" {
		cfg.WakeHiveFallback = true
		return nil
	}
	wc, err := hiveinfra.NewWakeClient(hiveCfg)
	if err != nil {
		return fmt.Errorf("init hive wake client: %w", err)
	}
	cfg.AgentWaker = wc
	return nil
}
