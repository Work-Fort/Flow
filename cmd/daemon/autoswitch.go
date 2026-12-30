// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"

	"github.com/charmbracelet/log"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	allotinfra "github.com/Work-Fort/Flow/internal/infra/allot"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
)

// autoSwitchKeys are the flags of the auto switch.
var autoSwitchKeys = []string{"auto-switch", "auto-switch-channel", "auto-switch-interval", "auto-switch-min-percent"}

func addAutoSwitchFlags(flags *pflag.FlagSet) {
	flags.String("auto-switch", "off", "Move agents with auto switch on in Hive to the first listed account with quota (Allot) and wake those with work waiting or whose old account no longer worked; agents moved by hand off their list stay unless that account is exhausted or refused: off, dry-run (only post what would happen) or on; needs --hive-url and --allot-url. dry-run and on also fire instance rules with on: allot.pool_reset")
	flags.String("auto-switch-channel", "workfort", "Sharkfin channel for the auto switch's dry-run lines and failures")
	flags.Duration("auto-switch-interval", 0, "How often the auto switch reads Allot and Hive (0: 2m)")
	flags.Float64("auto-switch-min-percent", 0, "Percent an account must have left to take agents, unless it has reset since Allot's last reading (0: 10)")
}

// injectAutoSwitch configures the auto switch from the flags.
func injectAutoSwitch(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	mode, err := autoswitch.ParseMode(viper.GetString("auto-switch"))
	if err != nil {
		return fmt.Errorf("--auto-switch: %w", err)
	}
	if mode == autoswitch.ModeOff {
		return nil
	}
	a := flowDaemon.AutoSwitchConfig{
		Mode:       mode,
		Channel:    viperTrimmed("auto-switch-channel"),
		Interval:   viper.GetDuration("auto-switch-interval"),
		MinPercent: viper.GetFloat64("auto-switch-min-percent"),
	}
	hiveCfg, err := serviceClientConfig("hive", serviceToken)
	if err != nil {
		return err
	}
	allotCfg, err := serviceClientConfig("allot", "")
	if err != nil {
		return err
	}
	if hiveCfg.BaseURL == "" || allotCfg.BaseURL == "" {
		return fmt.Errorf("--auto-switch=%s needs --hive-url and --allot-url", mode)
	}
	if a.Switcher, err = hiveinfra.NewAutoSwitchClient(hiveCfg); err != nil {
		return fmt.Errorf("auto switch: hive client: %w", err)
	}
	if a.Pools, err = allotinfra.New(allotCfg); err != nil {
		return fmt.Errorf("auto switch: allot client: %w", err)
	}
	cfg.AutoSwitch = a
	log.Info("auto switch configured", "mode", mode, "channel", a.Channel)
	return nil
}
