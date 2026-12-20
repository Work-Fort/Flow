// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

// TestDurationFlagsAreBound catches a flag that is missing from bindKeys: the
// daemon would read 0 for it, which switches a background loop off.
func TestDurationFlagsAreBound(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	NewCmd().Flags().VisitAll(func(f *pflag.Flag) {
		if f.Value.Type() != "duration" {
			return
		}
		if want, err := time.ParseDuration(f.DefValue); err != nil || viper.GetDuration(f.Name) != want {
			t.Errorf("--%s: the daemon reads %s, the default is %s", f.Name, viper.GetDuration(f.Name), f.DefValue)
		}
	})
}
