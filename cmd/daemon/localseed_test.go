// SPDX-License-Identifier: Apache-2.0

//go:build !e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/config"
	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

const seededPeerKey = "sfk_seededpeersecret"

// setup applies env to a fresh viper, as the daemon command does.
func setup(t *testing.T, env map[string]string) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	for k, v := range env {
		t.Setenv(k, v)
	}
	config.InitViper()
	NewCmd()
}

func seedDoc(peerURL string) map[string]any {
	peer := func(path, scope string) map[string]any {
		return map[string]any{"base_url": peerURL + path, "admin_key": seededPeerKey, "worker_scopes": []string{scope}}
	}
	return map[string]any{
		"schema": "workfort.local-seed/v1", "service": "flow",
		"oidc":          map[string]any{"issuer": "http://127.0.0.1:1", "jwks_url": "http://127.0.0.1:1/jwks", "audience": "workfort-local", "client_id": "workfort-app"},
		"human":         map[string]any{"sub": "human-sub", "role": "super_admin"},
		"worker_policy": map[string]any{"principal_prefix": "local-worker-", "role": "local-worker"},
		"peers":         map[string]any{"sharkfin": peer("/api", "agent-build"), "hive": peer("", "role:read"), "combine": peer("/api", "repo:read")},
	}
}

func writeSeed(t *testing.T, doc map[string]any) string {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, data, 0o400); err != nil {
		t.Fatal(err)
	}
	return path
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func openStore(t *testing.T, path string) domain.Store {
	t.Helper()
	s, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func revisions(t *testing.T, s domain.Store) int {
	t.Helper()
	revs, err := s.ListPolicyRevisions(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(revs)
}

// TestRunRefusesToStart covers the whole startup path up to the listeners.
func TestRunRefusesToStart(t *testing.T) {
	invalid := seedDoc("http://peer")
	invalid["service"] = "hive"
	loose := writeSeed(t, seedDoc("http://peer"))
	if err := os.Chmod(loose, 0o444); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ seed, want string }{
		"no seed and no policy": {filepath.Join(t.TempDir(), "absent.json"), "refusing to start"},
		"invalid seed":          {writeSeed(t, invalid), "service"},
		"readable by others":    {loose, "group or others"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			db := filepath.Join(t.TempDir(), "flow.db")
			setup(t, map[string]string{
				"FLOW_WORKER_RUNTIME": "local", "FLOW_SEED_FILE": c.seed, "FLOW_DB": db,
				"FLOW_BOT_KEYS_DIR": t.TempDir(), "FLOW_PORT": "0",
			})
			err := run()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("run() = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error()+logs.String(), "seededpeersecret") {
				t.Error("output reveals a key")
			}
			store := openStore(t, db)
			if n := revisions(t, store); n != 0 {
				t.Errorf("%d policy revisions were written", n)
			}
			if _, err := store.GetLocalSettings(t.Context()); !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("local settings were written: %v", err)
			}
		})
	}
}

func TestRequireLocalPolicy(t *testing.T) {
	for _, c := range []struct {
		runtime string
		active  bool
		ok      bool
	}{{"local", false, false}, {"local", true, true}, {"", false, true}, {"nexus", false, true}} {
		setup(t, map[string]string{"FLOW_WORKER_RUNTIME": c.runtime})
		if err := requireLocalPolicy(c.active); (err == nil) != c.ok {
			t.Errorf("runtime %q, policy active %v: %v", c.runtime, c.active, err)
		}
	}
}

func TestImportLocalSeedOnlyOnFirstLocalStart(t *testing.T) {
	logs := captureLogs(t)
	store := openStore(t, filepath.Join(t.TempDir(), "flow.db"))
	path := writeSeed(t, seedDoc("http://peer"))

	// Other modes do not even look at the file.
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []string{"", "nexus"} {
		setup(t, map[string]string{"FLOW_WORKER_RUNTIME": rt, "FLOW_SEED_FILE": path})
		if err := importLocalSeed(t.Context(), store); err != nil || revisions(t, store) != 0 {
			t.Fatalf("runtime %q: %v, %d revisions", rt, err, revisions(t, store))
		}
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}

	setup(t, map[string]string{"FLOW_WORKER_RUNTIME": "local", "FLOW_SEED_FILE": path})
	if err := importLocalSeed(t.Context(), store); err != nil || revisions(t, store) != 1 {
		t.Fatalf("first start: %v, %d revisions", err, revisions(t, store))
	}
	if strings.Contains(logs.String(), "already initialized") {
		t.Error("the first start logged that the seed was ignored")
	}

	// Once initialized, the file is ignored even if it is invalid.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := importLocalSeed(t.Context(), store); err != nil || revisions(t, store) != 1 {
		t.Fatalf("second start: %v, %d revisions", err, revisions(t, store))
	}
	if !strings.Contains(logs.String(), "seed ignored: already initialized") {
		t.Errorf("logs = %s", logs)
	}

	// Stored settings apply to local mode only, with or without the file.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if ls, err := storedLocalSettings(t.Context(), store); err != nil || ls == nil || len(ls.Peers) != 3 {
		t.Errorf("stored settings after the seed is gone: found %v, %v", ls != nil, err)
	}
	if m, err := policy.NewManager(t.Context(), store, nil, nil); err != nil || m.Current() == nil {
		t.Errorf("policy after the seed is gone: %v", err)
	}
	setup(t, map[string]string{"FLOW_WORKER_RUNTIME": ""})
	if ls, err := storedLocalSettings(t.Context(), store); err != nil || ls != nil {
		t.Errorf("stored settings outside local mode: found %v, %v", ls != nil, err)
	}
	if strings.Contains(logs.String(), "seededpeersecret") {
		t.Error("logs reveal a key")
	}
}

// TestStoredLocalSettingsWorkers: the names the seed gave the local-worker role
// come from the seed's policy revision, and later revisions do not add any.
func TestStoredLocalSettingsWorkers(t *testing.T) {
	store := openStore(t, "")
	doc := seedDoc("http://127.0.0.1:1")
	doc["identities"] = []any{
		map[string]any{"username": "helper-bot", "type": "service", "role": "local-worker", "keys": []string{}},
		map[string]any{"username": "svc", "type": "service", "role": "admin", "keys": []string{}},
	}
	setup(t, map[string]string{"FLOW_WORKER_RUNTIME": "local", "FLOW_SEED_FILE": writeSeed(t, doc)})
	if err := importLocalSeed(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	ls, err := storedLocalSettings(t.Context(), store)
	if err != nil || ls == nil || !slices.Equal(ls.Workers, []string{"helper-bot"}) {
		t.Fatalf("stored settings: %+v, %v", ls, err)
	}
	if got := seededWorkers(ls); !slices.Equal(got, []string{"helper-bot"}) || seededWorkers(nil) != nil {
		t.Errorf("seededWorkers = %v", got)
	}
}

func TestResolveOIDCConfig(t *testing.T) {
	stored := &domain.LocalSettings{OIDCIssuer: "http://seed", OIDCJWKSURL: "http://seed/jwks", OIDCAudience: "seed-aud", OIDCClientID: "seed-client"}

	setup(t, map[string]string{"FLOW_OIDC_AUDIENCES": "flag-aud", "FLOW_OIDC_JWKS_URL": "http://flag/jwks"})
	if c := resolveOIDCConfig(stored); c.Issuer != "http://seed" || c.JWKSURL != "http://seed/jwks" || c.ClientID != "seed-client" || !slices.Equal(c.Audiences, []string{"seed-aud"}) {
		t.Errorf("without an issuer flag: %+v", c)
	}
	if c := resolveOIDCConfig(nil); c.Issuer != "" {
		t.Errorf("without any settings: %+v", c)
	}
	setup(t, map[string]string{"FLOW_OIDC_ISSUER": "http://flag", "FLOW_OIDC_AUDIENCES": "", "FLOW_OIDC_JWKS_URL": ""})
	if c := resolveOIDCConfig(stored); c.Issuer != "http://flag" || c.JWKSURL != "" || c.ClientID != "" || len(c.Audiences) != 0 {
		t.Errorf("an issuer flag must replace all stored settings: %+v", c)
	}
}

// keyService records the requests of the /v1/api-keys client.
type keyService struct {
	mu   sync.Mutex
	reqs []string
}

func (k *keyService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reqs = append(k.reqs, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(`{"key":"minted"}`))
}

func TestSeededPeersAndOverrides(t *testing.T) {
	svc := &keyService{}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	store := openStore(t, "")
	path := writeSeed(t, seedDoc(srv.URL))
	setup(t, map[string]string{"FLOW_WORKER_RUNTIME": "local", "FLOW_SEED_FILE": path, "FLOW_LOCAL_WORKER_IMAGE": "adjutant"})
	if err := importLocalSeed(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	stored, err := storedLocalSettings(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}

	// mint returns each HTTP service's mint request, by service.
	mint := func() map[string]string {
		t.Helper()
		minters, err := localKeyMinters(store, stored)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, m := range minters {
			svc.reqs = nil
			if _, err := m.Mint(context.Background(), "local-worker-wi-1", "acp"); err != nil {
				t.Fatal(err)
			}
			out[m.Service()] = strings.Join(svc.reqs, "\n")
		}
		return out
	}
	want := func(path, key, scope string) string {
		return "POST " + path + " Bearer " + key + ` {"name":"local-worker-wi-1","principal":"local-worker-wi-1","scopes":["` + scope + `"]}`
	}
	// Only Hive is told the runtime; others refuse unknown fields.
	wantRuntime := func(path, key, scope string) string {
		return strings.TrimSuffix(want(path, key, scope), "}") + `,"runtime":"acp"}`
	}

	got := mint()
	for name, w := range map[string]string{
		"flow":     "",
		"sharkfin": want("/api/v1/api-keys", seededPeerKey, "agent-build"),
		"hive":     wantRuntime("/v1/api-keys", seededPeerKey, "role:read"),
		"combine":  want("/api/v1/api-keys", seededPeerKey, "repo:read"),
	} {
		if r, ok := got[name]; !ok || r != w {
			t.Errorf("%s: request = %q, want %q", name, r, w)
		}
	}
	keys, err := store.ListAPIKeys(t.Context())
	if err != nil || len(keys) != 1 || !slices.Equal(keys[0].Groups, []string{"local-worker"}) {
		t.Errorf("flow keys = %+v, %v", keys, err)
	}

	cfg := flowDaemon.ServerConfig{Store: store}
	if err := injectWorkerRuntime(&cfg, nexusAccess{}, stored); err != nil {
		t.Fatal(err)
	}
	wantEnv := map[string]string{"FLOW_URL": "http://flow:17200", "SHARKFIN_URL": srv.URL, "HIVE_URL": srv.URL, "COMBINE_URL": srv.URL}
	if !maps.Equal(cfg.WorkerDefaults.Env, wantEnv) {
		t.Errorf("worker env = %v, want %v", cfg.WorkerDefaults.Env, wantEnv)
	}

	// Flags replace one service's peer as a whole and leave the others alone.
	setup(t, map[string]string{
		"FLOW_LOCAL_SHARKFIN_URL": srv.URL + "/flag", "FLOW_LOCAL_SHARKFIN_ADMIN_KEY": "flagkey", "FLOW_LOCAL_SHARKFIN_KEY_SCOPES": "flagscope",
		"FLOW_LOCAL_FLOW_URL": "http://elsewhere", "FLOW_LOCAL_FLOW_KEY_SCOPES": "custom",
		"FLOW_LOCAL_HIVE_URL": srv.URL, "FLOW_LOCAL_HIVE_ADMIN_KEY": "flaghive", "FLOW_LOCAL_HIVE_KEY_SCOPES": "flagscope",
	})
	got = mint()
	if w := wantRuntime("/v1/api-keys", "flaghive", "flagscope"); got["hive"] != w {
		t.Errorf("overridden hive: %q, want %q", got["hive"], w)
	}
	if w := want("/flag/api/v1/api-keys", "flagkey", "flagscope"); got["sharkfin"] != w {
		t.Errorf("overridden sharkfin: %q, want %q", got["sharkfin"], w)
	}
	if w := want("/api/v1/api-keys", seededPeerKey, "repo:read"); got["combine"] != w {
		t.Errorf("combine beside an override: %q", got["combine"])
	}
	env := localWorkerEnv(stored)
	if env["SHARKFIN_URL"] != srv.URL+"/flag" || env["FLOW_URL"] != "http://elsewhere" || env["HIVE_URL"] != srv.URL {
		t.Errorf("overridden env = %v", env)
	}

	// A lone key flag is not completed from the seed.
	for _, flag := range []string{"ADMIN_KEY", "ADMIN_KEY_FILE", "KEY_SCOPES"} {
		t.Run(flag, func(t *testing.T) {
			setup(t, map[string]string{
				"FLOW_LOCAL_SHARKFIN_ADMIN_KEY": "", "FLOW_LOCAL_SHARKFIN_KEY_SCOPES": "",
				"FLOW_LOCAL_SHARKFIN_" + flag: "x",
			})
			if _, err := localKeyMinters(store, stored); err == nil {
				t.Error("flags were mixed with the seeded peer")
			}
		})
	}
}

func TestSeededConnections(t *testing.T) {
	logs := captureLogs(t)
	var mu sync.Mutex
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reqs = append(reqs, r.URL.Path+" "+r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	stored := &domain.LocalSettings{Peers: map[string]domain.LocalPeer{
		"sharkfin": {BaseURL: srv.URL + "/seed/api", AdminKey: seededPeerKey},
		"combine":  {BaseURL: srv.URL + "/seed/api/", AdminKey: seededPeerKey},
	}}
	const issue = "/api/v1/repos/app/issues/1 Bearer "

	// combine returns the request Flow's Combine adapter makes, or "" without one.
	combine := func(stored *domain.LocalSettings) string {
		t.Helper()
		forges, err := buildForgeRegistry(nil, stored)
		if err != nil {
			t.Fatal(err)
		}
		forge, ok := forges.Get("combine")
		if !ok {
			return ""
		}
		reqs = nil
		if _, err := forge.GetIssue(t.Context(), "app", 1); err != nil {
			t.Fatal(err)
		}
		return strings.Join(reqs, "\n")
	}
	sharkfin := func(stored *domain.LocalSettings) sharkfininfra.Config {
		t.Helper()
		cfg, err := resolveSharkfinConfig("service", stored)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	seededSharkfin := sharkfininfra.Config{BaseURL: srv.URL + "/seed", APIKey: seededPeerKey}

	// Flags without an address describe no connection and are not mixed in.
	setup(t, map[string]string{"FLOW_COMBINE_TOKEN": "flagkey", "FLOW_SHARKFIN_TOKEN": "flagkey"})
	if got, want := combine(stored), "/seed"+issue+seededPeerKey; got != want {
		t.Errorf("combine from the seed: %q, want %q", got, want)
	}
	if got := sharkfin(stored); got != seededSharkfin {
		t.Error("sharkfin is not connected as the seed says")
	}
	if got := combine(nil); got != "" || sharkfin(nil) != (sharkfininfra.Config{}) {
		t.Errorf("connections without flags and seed: %q, %v", got, sharkfin(nil).BaseURL)
	}

	// A flag for one service leaves the other on the seed, and a missing key is
	// not taken from the seed.
	setup(t, map[string]string{"FLOW_COMBINE_URL": srv.URL + "/flag"})
	if got, want := combine(stored), "/flag"+issue+"flagkey"; got != want {
		t.Errorf("combine from flags: %q, want %q", got, want)
	}
	if sharkfin(stored) != seededSharkfin {
		t.Error("a Combine flag changed the Sharkfin connection")
	}
	setup(t, map[string]string{"FLOW_COMBINE_URL": "", "FLOW_SHARKFIN_URL": srv.URL + "/flag", "FLOW_SHARKFIN_TOKEN": ""})
	if got := sharkfin(stored); got != (sharkfininfra.Config{BaseURL: srv.URL + "/flag", APIKey: "service"}) {
		t.Error("the Sharkfin flags were mixed with the seed")
	}
	if _, _, ok := seededConnection(stored, "sharkfin"); ok {
		t.Error("the connection from flags counts as seeded")
	}
	if got, want := combine(stored), "/seed"+issue+seededPeerKey; got != want {
		t.Errorf("combine beside a Sharkfin flag: %q, want %q", got, want)
	}
	if strings.Contains(logs.String(), "seededpeersecret") {
		t.Error("logs reveal a key")
	}
}
