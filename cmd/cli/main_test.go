// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"os"
	"testing"
)

// clientEnvVars are the FLOW_* and SHARKFIN_* variables the CLI client resolves. Step B VMs
// export real values for them (mTLS certs, daemon URL, identity), which would
// otherwise leak into hermetic tests.
var clientEnvVars = []string{
	"FLOW_URL", "FLOW_BIND", "FLOW_PORT", "FLOW_IDENTITY",
	"FLOW_CA_CERT", "FLOW_CLIENT_CERT", "FLOW_CLIENT_KEY",
	"FLOW_TOKEN", "FLOW_TOKEN_FILE", "FLOW_CREDENTIALS_FILE",
	"SHARKFIN_URL", "SHARKFIN_DAEMON", "SHARKFIN_TOKEN", "SHARKFIN_TOKEN_FILE", "SHARKFIN_CREDENTIALS_FILE",
	"SHARKFIN_CLIENT_CERT", "SHARKFIN_CLIENT_KEY", "SHARKFIN_CA_CERT",
}

// TestMain scrubs the caller's Flow client environment and isolates XDG
// config discovery (~/.config/flow) so tests pass unmodified inside agent VMs.
// Individual tests still set what they need via t.Setenv.
func TestMain(m *testing.M) {
	for _, k := range clientEnvVars {
		_ = os.Unsetenv(k)
	}
	xdg, err := os.MkdirTemp("", "flow-test-xdg-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create temp XDG_CONFIG_HOME:", err)
		os.Exit(1)
	}
	_ = os.Setenv("XDG_CONFIG_HOME", xdg)
	code := m.Run()
	_ = os.RemoveAll(xdg)
	os.Exit(code)
}
