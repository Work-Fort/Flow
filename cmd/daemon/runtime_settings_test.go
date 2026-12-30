// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"strings"
	"testing"

	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestRuntimeSeed(t *testing.T) {
	for _, c := range []struct {
		mode, wake, advertise string
		want                  domain.RuntimeSettings
		err                   string
	}{
		{"", "true", "false", domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOff, WakeController: true}, ""},
		{"dry-run", "false", "1", domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchDryRun, AdvertiseNotificationPath: true}, ""},
		{"on", "true", "true", domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOn, WakeController: true, AdvertiseNotificationPath: true}, ""},
		{"sometimes", "true", "false", domain.RuntimeSettings{}, "--auto-switch"},
		{"off", "yes please", "false", domain.RuntimeSettings{}, "--wake-controller"},
		{"off", "true", "fasle", domain.RuntimeSettings{}, "--advertise-notification-path"},
	} {
		for key, v := range map[string]string{"auto-switch": c.mode, "wake-controller": c.wake, "advertise-notification-path": c.advertise} {
			old := viper.Get(key)
			viper.Set(key, v)
			t.Cleanup(func() { viper.Set(key, old) })
		}
		got, err := runtimeSeed()
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%+v: %v", c, err)
			}
			continue
		}
		if err != nil || !got.Equal(c.want) {
			t.Errorf("%+v: got %+v, %v", c, got, err)
		}
	}
}
