// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"os"
	"slices"
	"testing"
)

// unreachableDSN makes any attempt to reset or use the database fail.
const unreachableDSN = "postgres://postgres@127.0.0.1:1/flow_test?sslmode=disable&connect_timeout=2"

func requireBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("FLOW_BINARY")
	if binary == "" {
		t.Skip("FLOW_BINARY not set; run via 'mise run e2e'")
	}
	return binary
}

// expectOnlyDB checks that the daemon got want as its only database.
func expectOnlyDB(t *testing.T, d *Daemon, want string) {
	t.Helper()
	var got []string
	for i, a := range d.cmd.Args {
		if a == "--db" {
			got = append(got, d.cmd.Args[i+1])
		}
	}
	if !slices.Equal(got, []string{want}) {
		t.Errorf("the daemon got %d --db arguments, want only the kept database", len(got))
	}
}

// The release workflow sets FLOW_DB for the whole CI run. A daemon with a kept
// database must leave that one alone.
func TestStartDaemon_KeptDBIgnoresEnvFlowDB(t *testing.T) {
	binary := requireBinary(t)
	dbArgs := KeptDB(t)
	t.Setenv("FLOW_DB", unreachableDSN)

	jwks := StartJWKSStub()
	defer jwks.Stop()
	pylonAddr, stopPylon := StartPylonStub(nil)
	defer stopPylon()

	d, err := StartDaemon(t, binary, pylonAddr, jwks.Addr, jwks.SignJWT, WithExtraArgs(dbArgs...))
	if err != nil {
		t.Fatalf("start daemon with a kept database: %v", err)
	}
	defer d.Stop(t)
	expectOnlyDB(t, d, dbArgs[1])
}

// On the Postgres backend, a kept database also replaces the shared one.
func TestNewEnv_KeptDBIgnoresSharedPostgres(t *testing.T) {
	requireBinary(t)
	dbArgs := KeptDB(t) // before Setenv: it may need the real server
	t.Setenv("FLOW_DB", unreachableDSN)
	t.Setenv("FLOW_E2E_PG_DSN", unreachableDSN)

	env := NewEnv(t, WithBackend("postgres"), WithEnvExtraArgs(dbArgs...))
	defer env.Cleanup(t)
	expectOnlyDB(t, env.Daemon, dbArgs[1])
}
