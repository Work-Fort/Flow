// SPDX-License-Identifier: Apache-2.0
package peers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func peersTestStore(t *testing.T) domain.Store {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// fakeHiveServer answers GET /v1/agents and counts the calls.
func fakeHiveServer(t *testing.T, calls *atomic.Int32, auth *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/agents" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		auth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"a1","name":"agent-1","team_id":"t1"}]`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakePylon counts its requests and lists only a Hive at hiveURL.
func fakePylon(t *testing.T, calls *atomic.Int32, hiveURL string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"services":[{"name":"hive","base_url":%q}]}`, hiveURL)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// serve connects p and serves cfg with it.
func serve(t *testing.T, p Config) (*http.Server, flowDaemon.ServerConfig) {
	t.Helper()
	cfg := flowDaemon.ServerConfig{Evaluators: evaluators.New(), Health: flowDaemon.NewHealthService(), Store: peersTestStore(t)}
	if err := p.Connect(&cfg); err != nil {
		t.Fatal(err)
	}
	srv, _, _, err := flowDaemon.NewServers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv, cfg
}

func getAgents(t *testing.T, srv *http.Server) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/agents", nil))
	return rr
}

func TestPeersHive_DirectWithoutPylon(t *testing.T) {
	var calls atomic.Int32
	var auth atomic.Value
	hive := fakeHiveServer(t, &calls, &auth)

	srv, _ := serve(t, Config{
		Hive: svcclient.Config{Name: "hive", BaseURL: hive.URL, Token: "hvk_direct"},
	})
	rr := getAgents(t, srv)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "agent-1") {
		t.Fatalf("GET /v1/agents: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("hive calls = %d, want 1", calls.Load())
	}
	if got, _ := auth.Load().(string); got != "Bearer hvk_direct" {
		t.Fatalf("Authorization = %q", got)
	}
}

func TestPeersHive_NoHiveNoAgentRoutes(t *testing.T) {
	srv, _ := serve(t, Config{})
	if rr := getAgents(t, srv); rr.Code == http.StatusOK {
		t.Fatalf("GET /v1/agents without Hive answered 200: %s", rr.Body.String())
	}
}

func TestPeersHive_PylonDiscoveryWithoutHiveURL(t *testing.T) {
	var hiveCalls, pylonCalls atomic.Int32
	var auth atomic.Value
	pylonHive := fakeHiveServer(t, &hiveCalls, &auth)
	pylon := fakePylon(t, &pylonCalls, pylonHive.URL)

	srv, _ := serve(t, Config{
		ServiceToken: "svc",
		PylonURL:     pylon.URL,
		PylonHive:    "hive", PylonSharkfin: "sharkfin",
	})
	if rr := getAgents(t, srv); rr.Code != http.StatusOK || hiveCalls.Load() != 1 {
		t.Fatalf("GET /v1/agents: status=%d pylon-hive calls=%d body=%s", rr.Code, hiveCalls.Load(), rr.Body.String())
	}
	if got, _ := auth.Load().(string); got != "Bearer svc" {
		t.Fatalf("Authorization = %q", got)
	}
}

func TestPeersHive_OverridesPylonDiscovery(t *testing.T) {
	var hiveCalls, decoyCalls, pylonCalls atomic.Int32
	var auth, decoyAuth atomic.Value
	hive := fakeHiveServer(t, &hiveCalls, &auth)
	decoy := fakeHiveServer(t, &decoyCalls, &decoyAuth)
	pylon := fakePylon(t, &pylonCalls, decoy.URL)

	srv, _ := serve(t, Config{
		PylonURL:  pylon.URL,
		PylonHive: "hive", PylonSharkfin: "sharkfin",
		Hive: svcclient.Config{Name: "hive", BaseURL: hive.URL, Token: "hvk_direct"},
	})
	if rr := getAgents(t, srv); rr.Code != http.StatusOK || hiveCalls.Load() != 1 {
		t.Fatalf("GET /v1/agents: status=%d hive calls=%d body=%s", rr.Code, hiveCalls.Load(), rr.Body.String())
	}
	if n := decoyCalls.Load(); n != 0 {
		t.Fatalf("Pylon-discovered Hive called %d times", n)
	}
	// Pylon is asked once, for Sharkfin only.
	if n := pylonCalls.Load(); n != 1 {
		t.Fatalf("pylon calls = %d, want 1 (sharkfin lookup only)", n)
	}
}

func TestPeersHive_SkipsPylonWhenAllDirect(t *testing.T) {
	var hiveCalls, pylonCalls atomic.Int32
	var auth atomic.Value
	hive := fakeHiveServer(t, &hiveCalls, &auth)
	pylon := fakePylon(t, &pylonCalls, "http://127.0.0.1:1")
	// A Sharkfin that refuses everything: registration failures only log.
	sharkfin := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(sharkfin.Close)

	srv, _ := serve(t, Config{
		PylonURL:  pylon.URL,
		PylonHive: "hive", PylonSharkfin: "sharkfin",
		Hive:     svcclient.Config{Name: "hive", BaseURL: hive.URL, Token: "hvk_direct"},
		Sharkfin: sharkfininfra.Config{BaseURL: sharkfin.URL, APIKey: "sfk_test"},
	})
	if rr := getAgents(t, srv); rr.Code != http.StatusOK {
		t.Fatalf("GET /v1/agents: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if n := pylonCalls.Load(); n != 0 {
		t.Fatalf("pylon contacted %d times", n)
	}
}

func TestPeersHive_InvalidConfigFails(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]svcclient.Config{
		"cert without key":  {BaseURL: "https://hive.test", ClientCert: filepath.Join(dir, "c.pem")},
		"missing keypair":   {BaseURL: "https://hive.test", ClientCert: filepath.Join(dir, "c.pem"), ClientKey: filepath.Join(dir, "k.pem")},
		"missing CA bundle": {BaseURL: "https://hive.test", CACert: filepath.Join(dir, "ca.pem")},
	}
	for name, hc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := (Config{Hive: hc}).Connect(&flowDaemon.ServerConfig{}); err == nil {
				t.Fatal("Connect accepted a broken Hive config")
			}
		})
	}
}

// TestPeersWakeViaPylon checks what the Hive that Pylon finds is used for, and
// that what the flags set stays.
func TestPeersWakeViaPylon(t *testing.T) {
	var calls atomic.Int32
	pylon := fakePylon(t, &calls, "http://hive.invalid")
	p := Config{PylonURL: pylon.URL, PylonHive: "hive", PylonSharkfin: "sharkfin", ServiceToken: "svc"}

	var plain flowDaemon.ServerConfig
	p.WakeViaPylon = false
	if err := p.Connect(&plain); err != nil || plain.AgentWaker != nil || plain.AgentWakeSpecs != nil {
		t.Fatalf("not asked for: waker %v, specs %v, %v", plain.AgentWaker, plain.AgentWakeSpecs, err)
	}
	if h := plain.Hive; h.Identity == nil || h.Agents == nil || h.Switches == nil || h.Principals == nil || h.Teams == nil || h.Memory == nil ||
		plain.ModelIssues == nil || plain.CeremonyOrigins == nil || plain.Provisioning == nil {
		t.Fatalf("a port is missing: %+v", plain)
	}
	if plain.Sharkfin != nil {
		t.Fatalf("sharkfin = %v, but Pylon has none", plain.Sharkfin)
	}

	local := flowDaemon.ServerConfig{LocalAgentWake: true}
	if err := p.Connect(&local); err != nil || local.AgentWaker != nil || local.AgentWakeSpecs == nil {
		t.Fatalf("local runtime: waker %v, specs %v, %v", local.AgentWaker, local.AgentWakeSpecs, err)
	}

	p.WakeViaPylon = true
	var cluster flowDaemon.ServerConfig
	if err := p.Connect(&cluster); err != nil {
		t.Fatal(err)
	}
	waker, ok := cluster.AgentWaker.(*hiveinfra.WakeClient)
	if !ok || cluster.AgentWakeSpecs == nil || cluster.Hive.Missing {
		t.Fatalf("waker = %T, specs = %v, Hive missing = %v", cluster.AgentWaker, cluster.AgentWakeSpecs, cluster.Hive.Missing)
	}
	noHive := p
	noHive.PylonHive = "not-there"
	var without flowDaemon.ServerConfig
	if err := noHive.Connect(&without); err != nil || !without.Hive.Missing {
		t.Fatalf("Pylon has no Hive: missing = %v, %v", without.Hive.Missing, err)
	}
	if err := p.Connect(&cluster); err != nil || cluster.AgentWaker != waker {
		t.Fatalf("the configured waker was replaced: %v", err)
	}
}

// Without any service nothing may be a nil pointer in a set port.
func TestPeersNone(t *testing.T) {
	var cfg flowDaemon.ServerConfig
	if err := (Config{}).Connect(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Hive != (flowDaemon.Hive{}) || cfg.Sharkfin != nil || cfg.CeremonyOrigins != nil || cfg.ModelIssues != nil {
		t.Fatalf("cfg = %+v", cfg)
	}
}
