// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"math"
	"strconv"

	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/domain"
)

// onlySeeds ends the help of the flags that runtimeSeed reads.
const onlySeeds = " Read only at the first start on a database; change it later with `flow settings runtime set`"

const workerTimeoutKey = "nexus-vm-max-duration-sec"

// workerTimeoutSeed reads the worker timeout. Only an explicit 0 is unlimited.
func workerTimeoutSeed() (uint32, error) {
	if !viper.IsSet(workerTimeoutKey) { // not for the default of the flag
		return domain.DefaultWorkerTimeoutSeconds, nil
	}
	v := viperTrimmed(workerTimeoutKey)
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("--%s: %q is not a number of seconds from 0 (unlimited) to %d", workerTimeoutKey, v, uint32(math.MaxUint32))
	}
	return uint32(n), nil
}

// runtimeSeed reads the runtime settings from the flags and the environment.
func runtimeSeed() (domain.RuntimeSettings, error) {
	var s domain.RuntimeSettings
	mode, err := autoswitch.ParseMode(viper.GetString("auto-switch"))
	if err != nil {
		return s, fmt.Errorf("--auto-switch: %w", err)
	}
	s.AutoSwitch = domain.AutoSwitchMode(mode)
	for key, to := range map[string]*bool{
		"wake-controller": &s.WakeController, "advertise-notification-path": &s.AdvertiseNotificationPath,
	} {
		// GetBool would take a typo for false, and it would be stored.
		if *to, err = strconv.ParseBool(viperTrimmed(key)); err != nil {
			return s, fmt.Errorf("--%s: %q is not true or false", key, viperTrimmed(key))
		}
	}
	return s, nil
}
