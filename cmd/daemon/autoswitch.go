// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"github.com/charmbracelet/log"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	allotinfra "github.com/Work-Fort/Flow/internal/infra/allot"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
)

// autoSwitchKeys are the flags of the auto switch.
var autoSwitchKeys = []string{"auto-switch", "auto-switch-channel", "auto-switch-interval", "auto-switch-min-percent"}

func addAutoSwitchFlags(flags *pflag.FlagSet) {
	flags.String("auto-switch", "off", "Move agents with auto switch on in Hive to the first listed account with quota (Allot) and wake those with work waiting or whose old account no longer worked; agents moved by hand off their list stay unless that account is exhausted or refused: off, dry-run (only post what would happen) or on; needs --hive-url and --allot-url. dry-run and on also fire instance rules with on: allot.pool_reset."+onlySeeds)
	flags.String("auto-switch-channel", "workfort", "Sharkfin channel for the auto switch's dry-run lines and failures")
	flags.Duration("auto-switch-interval", 0, "How often the auto switch reads Allot and Hive (0: 2m)")
	flags.Float64("auto-switch-min-percent", 0, "Percent an account must have left to take agents, unless it has reset since Allot's last reading (0: 10)")
}

// injectAutoSwitch gives the auto switch what it needs, whether or not it is on:
// the runtime settings can switch it on later. What isn't configured, or not
// correctly, only keeps it from running.
func injectAutoSwitch(cfg *flowDaemon.ServerConfig, serviceToken string) {
	a := flowDaemon.AutoSwitchConfig{
		Channel:    viperTrimmed("auto-switch-channel"),
		Interval:   viper.GetDuration("auto-switch-interval"),
		MinPercent: viper.GetFloat64("auto-switch-min-percent"),
	}
	if hiveCfg, err := serviceClientConfig("hive", serviceToken); err != nil {
		log.Warn("auto switch: hive is not usable", "err", err)
	} else if hiveCfg.BaseURL != "" {
		if c, err := hiveinfra.NewAutoSwitchClient(hiveCfg); err != nil {
			log.Warn("auto switch: hive is not usable", "err", err)
		} else {
			a.Switcher = c
		}
	}
	if allotCfg, err := serviceClientConfig("allot", ""); err != nil {
		log.Warn("auto switch: allot is not usable", "err", err)
	} else if allotCfg.BaseURL != "" {
		if c, err := allotinfra.New(allotCfg); err != nil {
			log.Warn("auto switch: allot is not usable", "err", err)
		} else {
			a.Pools = c
		}
	}
	cfg.AutoSwitch = a
}
