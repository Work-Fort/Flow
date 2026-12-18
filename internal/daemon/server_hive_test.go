// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func hiveTestStore(t *testing.T) domain.Store {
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

func getAgents(t *testing.T, srv *http.Server) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/agents", nil))
	return rr
}

func TestServerConfigHive_DirectWithoutPylon(t *testing.T) {
	var calls atomic.Int32
	var auth atomic.Value
	hive := fakeHiveServer(t, &calls, &auth)

	srv, _ := NewServer(ServerConfig{
		Health: NewHealthService(),
		Store:  hiveTestStore(t),
		Hive:   svcclient.Config{Name: "hive", BaseURL: hive.URL, Token: "hvk_direct"},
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

func TestServerConfigHive_NoHiveNoAgentRoutes(t *testing.T) {
	srv, _ := NewServer(ServerConfig{Health: NewHealthService(), Store: hiveTestStore(t)})
	if rr := getAgents(t, srv); rr.Code == http.StatusOK {
		t.Fatalf("GET /v1/agents without Hive answered 200: %s", rr.Body.String())
	}
}

func TestServerConfigHive_PylonDiscoveryWithoutHiveURL(t *testing.T) {
	var hiveCalls, pylonCalls atomic.Int32
	var auth atomic.Value
	pylonHive := fakeHiveServer(t, &hiveCalls, &auth)
	pylon := fakePylon(t, &pylonCalls, pylonHive.URL)

	srv, _ := NewServer(ServerConfig{
		Health:        NewHealthService(),
		Store:         hiveTestStore(t),
		ServiceToken:  "svc",
		PylonURL:      pylon.URL,
		PylonServices: PylonServices{Hive: "hive", Sharkfin: "sharkfin"},
	})
	if rr := getAgents(t, srv); rr.Code != http.StatusOK || hiveCalls.Load() != 1 {
		t.Fatalf("GET /v1/agents: status=%d pylon-hive calls=%d body=%s", rr.Code, hiveCalls.Load(), rr.Body.String())
	}
	if got, _ := auth.Load().(string); got != "Bearer svc" {
		t.Fatalf("Authorization = %q", got)
	}
}

func TestServerConfigHive_OverridesPylonDiscovery(t *testing.T) {
	var hiveCalls, decoyCalls, pylonCalls atomic.Int32
	var auth, decoyAuth atomic.Value
	hive := fakeHiveServer(t, &hiveCalls, &auth)
	decoy := fakeHiveServer(t, &decoyCalls, &decoyAuth)
	pylon := fakePylon(t, &pylonCalls, decoy.URL)

	srv, _ := NewServer(ServerConfig{
		Health:        NewHealthService(),
		Store:         hiveTestStore(t),
		PylonURL:      pylon.URL,
		PylonServices: PylonServices{Hive: "hive", Sharkfin: "sharkfin"},
		Hive:          svcclient.Config{Name: "hive", BaseURL: hive.URL, Token: "hvk_direct"},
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

func TestServerConfigHive_SkipsPylonWhenAllDirect(t *testing.T) {
	var hiveCalls, pylonCalls atomic.Int32
	var auth atomic.Value
	hive := fakeHiveServer(t, &hiveCalls, &auth)
	pylon := fakePylon(t, &pylonCalls, "http://127.0.0.1:1")
	// A Sharkfin that refuses everything: registration failures only log.
	sharkfin := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(sharkfin.Close)

	srv, _ := NewServer(ServerConfig{
		Health:        NewHealthService(),
		Store:         hiveTestStore(t),
		PylonURL:      pylon.URL,
		PylonServices: PylonServices{Hive: "hive", Sharkfin: "sharkfin"},
		Hive:          svcclient.Config{Name: "hive", BaseURL: hive.URL, Token: "hvk_direct"},
		Sharkfin:      sharkfininfra.Config{BaseURL: sharkfin.URL, APIKey: "sfk_test"},
	})
	if rr := getAgents(t, srv); rr.Code != http.StatusOK {
		t.Fatalf("GET /v1/agents: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if n := pylonCalls.Load(); n != 0 {
		t.Fatalf("pylon contacted %d times", n)
	}
}

func TestServerConfigHive_InvalidConfigFails(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]svcclient.Config{
		"cert without key":  {BaseURL: "https://hive.test", ClientCert: filepath.Join(dir, "c.pem")},
		"missing keypair":   {BaseURL: "https://hive.test", ClientCert: filepath.Join(dir, "c.pem"), ClientKey: filepath.Join(dir, "k.pem")},
		"missing CA bundle": {BaseURL: "https://hive.test", CACert: filepath.Join(dir, "ca.pem")},
	}
	for name, hc := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, _, err := NewServers(ServerConfig{Health: NewHealthService(), Store: hiveTestStore(t), Hive: hc})
			if err == nil {
				t.Fatal("NewServers accepted a broken Hive config")
			}
		})
	}
}
