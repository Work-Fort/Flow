// SPDX-License-Identifier: Apache-2.0
package embed_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	flowdaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/pkg/embed"
)

// fort is one module and the names that only its policy knows.
type fort struct {
	name string
	dsn  string
	m    *embed.Module
	// admin may do everything, reader only read, and stranger has a valid key but
	// no rights.
	admin, reader, stranger string
	made                    records
}

func newFort(name, dsn string) *fort { return &fort{name: name, dsn: dsn} }

func (f *fort) config() embed.Config {
	return embed.Config{
		FortID: "fort-" + f.name, Version: "v-" + f.name, DatabaseDSN: f.dsn, Logger: slog.New(slog.DiscardHandler),
		RequireAuth: true, RequirePolicy: true,
		PolicyContent: fmt.Sprintf(`{
			// Each fort knows only its own people.
			"flow": [
				{"project": "*", "principals": ["admin-%[1]s"], "capabilities": ["*"]},
				{"project": "*", "principals": ["reader-%[1]s"], "capabilities": ["project:read", "instance:read", "work_item:read"]},
			],
		}`, f.name),
	}
}

// startAll starts the forts at the same time.
func startAll(t *testing.T, forts ...*fort) {
	t.Helper()
	errs := make([]error, len(forts))
	var wg sync.WaitGroup
	for i, f := range forts {
		wg.Go(func() { f.m, errs[i] = embed.Start(t.Context(), f.config()) })
	}
	wg.Wait()
	for i, f := range forts {
		if errs[i] != nil {
			t.Errorf("start %s: %v", f.name, errs[i])
			continue
		}
		t.Cleanup(func() { _ = f.m.Close(context.Background()) })
	}
	if t.Failed() {
		t.FailNow()
	}
	for _, f := range forts {
		f.admin, f.reader, f.stranger = f.key(t, "admin-"+f.name), f.key(t, "reader-"+f.name), f.key(t, "stranger-"+f.name)
	}
}

// key stores an API key for principal in the fort's database, as `flow admin key
// create` does.
func (f *fort) key(t *testing.T, principal string) string {
	t.Helper()
	store, err := infra.Open(f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	plain, id, hash, err := flowauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAPIKey(t.Context(), &domain.APIKey{
		ID: id, Name: principal, Principal: principal, Groups: []string{}, KeyHash: hash, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	return plain
}

func do(t *testing.T, h http.Handler, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, path, &buf)
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// want checks the status of a request and returns the answer's body.
func want(t *testing.T, h http.Handler, status int, method, path, key string, body any) string {
	t.Helper()
	w := do(t, h, method, path, key, body)
	if w.Code != status {
		t.Errorf("%s %s = %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	return w.Body.String()
}

func create(t *testing.T, h http.Handler, path, key string, body any) (id string) {
	t.Helper()
	w := do(t, h, http.MethodPost, path, key, body)
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusCreated || out.ID == "" {
		t.Fatalf("POST %s = %d, %v: %s", path, w.Code, err, w.Body)
	}
	return out.ID
}

type records struct{ project, instance, item string }

// paths are where the records can be read.
func (r records) paths() []string {
	return []string{"/v1/projects/" + r.project, "/v1/instances/" + r.instance, "/v1/items/" + r.item}
}

// fill creates the fort's records, once.
func (f *fort) fill(t *testing.T) records {
	t.Helper()
	if f.made != (records{}) {
		return f.made
	}
	h := f.m.Handler()
	var r records
	r.project = create(t, h, "/v1/projects", f.admin, map[string]any{
		"name": "project-" + f.name, "channel_name": "general", "channel_already_exists": true,
	})
	r.instance = create(t, h, "/v1/instances", f.admin, map[string]any{
		"template_id": "dual-forge-sdlc", "team_id": "team", "project_id": r.project, "name": "instance-" + f.name,
	})
	r.item = create(t, h, "/v1/instances/"+r.instance+"/items", f.admin, map[string]any{"title": "item-" + f.name})
	f.made = r
	return r
}

// checkIsolation checks that a and b, which run in one process, share nothing.
func checkIsolation(t *testing.T, a, b *fort) {
	made := map[*fort]records{a: a.fill(t), b: b.fill(t)}
	for _, pair := range [][2]*fort{{a, b}, {b, a}} {
		f, other := pair[0], pair[1]
		h := f.m.Handler()

		// Everyone has the rights of this fort's policy.
		want(t, h, http.StatusUnauthorized, "GET", "/v1/projects", "", nil)
		want(t, h, http.StatusForbidden, "GET", "/v1/projects/"+made[f].project, f.stranger, nil)
		want(t, h, http.StatusForbidden, "POST", "/v1/projects", f.reader, map[string]any{"name": "x", "channel_name": "x"})
		for _, p := range made[f].paths() {
			want(t, h, http.StatusOK, "GET", p, f.reader, nil)
		}

		// The other fort's keys are unknown here. A key for the other fort's admin
		// is valid if it is in this database, but has no rights.
		for _, key := range []string{other.admin, other.reader} {
			want(t, h, http.StatusUnauthorized, "GET", "/v1/projects", key, nil)
			want(t, h, http.StatusUnauthorized, "GET", "/v1/items/"+made[f].item, key, nil)
		}
		foreign := f.key(t, "admin-"+other.name)
		want(t, h, http.StatusForbidden, "GET", "/v1/projects/"+made[f].project, foreign, nil)
		want(t, h, http.StatusForbidden, "POST", "/v1/projects", foreign, map[string]any{"name": "x", "channel_name": "x"})

		// Nothing of the other fort is here.
		for _, p := range made[other].paths() {
			want(t, h, http.StatusNotFound, "GET", p, f.admin, nil)
		}
		for path, own := range map[string]string{
			"/v1/projects": "project-", "/v1/instances": "instance-", "/v1/instances/" + made[f].instance + "/items": "item-",
		} {
			body := want(t, h, http.StatusOK, "GET", path, f.admin, nil)
			if !strings.Contains(body, own+f.name) || strings.Contains(body, own+other.name) {
				t.Errorf("%s: GET %s = %s", f.name, path, body)
			}
		}

		// Without the UI in the build, the manifest comes with a 503.
		var manifest struct{ Name, Version string }
		w := do(t, h, "GET", "/ui/health", "", nil)
		if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil || manifest.Name != "flow" || manifest.Version != "v-"+f.name {
			t.Errorf("%s: GET /ui/health = %d, %v: %s", f.name, w.Code, err, w.Body)
		}
		for _, p := range []string{"/healthz", "/readyz"} {
			want(t, h, http.StatusOK, "GET", p, "", nil)
		}

		metrics := want(t, f.m.MetricsHandler(), http.StatusOK, "GET", "/metrics", "", nil)
		if !strings.Contains(metrics, `version="v-`+f.name+`"`) || !strings.Contains(metrics, `flow_items{instance="instance-`+f.name+`"`) ||
			strings.Contains(metrics, "-"+other.name+`"`) {
			t.Errorf("%s: metrics = %s", f.name, metrics)
		}
	}
}

func checkClose(t *testing.T, a, b *fort) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for range 2 {
		if err := a.m.Close(ctx); err != nil {
			t.Errorf("close %s: %v", a.name, err)
		}
	}
	want(t, a.m.Handler(), http.StatusServiceUnavailable, "GET", "/readyz", "", nil)
	// The other one goes on.
	want(t, b.m.Handler(), http.StatusOK, "GET", "/v1/projects", b.admin, nil)
	if err := b.m.Close(ctx); err != nil {
		t.Errorf("close %s: %v", b.name, err)
	}
}

func TestEmbedConcurrentFortIsolation(t *testing.T) {
	t.Parallel()
	before := slog.Default()
	dir := t.TempDir()
	a, b := newFort("alpha", filepath.Join(dir, "a.db")), newFort("beta", filepath.Join(dir, "b.db"))
	startAll(t, a, b)
	checkIsolation(t, a, b)
	checkClose(t, a, b)
	if slog.Default() != before {
		t.Error("the default logger changed")
	}
}

// postgresDSN returns the DSNs of databases and schemas on the Postgres server of
// the tests.
func postgresDSN(t *testing.T) (admin *sql.DB, dsn func(database, schema string) string) {
	t.Helper()
	base := cmp.Or(os.Getenv("FLOW_TEST_POSTGRES_DSN"), os.Getenv("FLOW_DB"))
	if base == "" {
		t.Skip("neither FLOW_TEST_POSTGRES_DSN nor FLOW_DB is set; `mise run test` sets a default")
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		t.Fatal("FLOW_TEST_POSTGRES_DSN or FLOW_DB is not a Postgres URL")
	}
	if admin, err = sql.Open("pgx", u.String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	return admin, func(database, schema string) string {
		at := *u
		at.Path = "/" + database
		q := at.Query()
		if schema != "" {
			q.Set("search_path", schema)
		}
		at.RawQuery = q.Encode()
		return at.String()
	}
}

// TestEmbedPostgres migrates two schemas of one database and another database at the
// same time.
func TestEmbedPostgres(t *testing.T) {
	t.Parallel()
	admin, dsn := postgresDSN(t)
	suffix := strings.ToLower(rand.Text())
	one, two := "flow_embed_1_"+suffix, "flow_embed_2_"+suffix
	for _, name := range []string{one, two} {
		if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		})
	}
	db, err := sql.Open("pgx", dsn(one, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE SCHEMA alpha; CREATE SCHEMA beta"); err != nil {
		t.Fatal(err)
	}

	a, b, c := newFort("alpha", dsn(one, "alpha")), newFort("beta", dsn(one, "beta")), newFort("gamma", dsn(two, ""))
	startAll(t, a, b, c)

	versions := map[string]int{}
	rows, err := db.Query(`SELECT 'alpha', max(version_id) FROM alpha.goose_db_version UNION ALL SELECT 'beta', max(version_id) FROM beta.goose_db_version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var schema string
		var version int
		if err := rows.Scan(&schema, &version); err != nil {
			t.Fatal(err)
		}
		versions[schema] = version
	}
	if err := rows.Err(); err != nil || versions["alpha"] == 0 || versions["alpha"] != versions["beta"] {
		t.Errorf("migrated versions = %v, %v", versions, err)
	}
	var public int
	if err := db.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`).Scan(&public); err != nil || public != 0 {
		t.Errorf("tables outside the schemas = %d, %v", public, err)
	}

	checkIsolation(t, a, b)
	checkIsolation(t, b, c)
	checkClose(t, a, b)
	checkReopen(t, c)
}

// checkReopen fills f, closes it, and reads everything back with what the flow
// daemon uses, and then with a module again.
func checkReopen(t *testing.T, f *fort) {
	made := f.fill(t)
	read := func(h http.Handler) map[string]string {
		out := map[string]string{}
		for _, p := range append(made.paths(), "/v1/projects", "/v1/instances", "/v1/templates", "/v1/vocabularies", "/v1/policy") {
			out[p] = want(t, h, http.StatusOK, "GET", p, f.admin, nil)
		}
		return out
	}
	same := func(name string, got, before map[string]string) {
		for p, body := range before {
			if got[p] != body {
				t.Errorf("%s: GET %s = %s\nbefore: %s", name, p, got[p], body)
			}
		}
	}
	before := read(f.m.Handler())
	if err := f.m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	store, err := infra.Open(f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mgr, err := policy.NewManager(t.Context(), store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !mgr.Configured() {
		t.Error("the policy is not in the database")
	}
	srv, _, _, err := flowdaemon.NewServers(flowdaemon.ServerConfig{
		Evaluators: evaluators.New(), Health: flowdaemon.NewHealthService(), Store: store, Policy: mgr, RequireAuth: true, RequirePolicy: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	same("daemon", read(srv.Handler), before)
	want(t, srv.Handler, http.StatusForbidden, "GET", "/v1/projects/"+made.project, f.stranger, nil)
	// A record of the daemon is there for the module too.
	late := create(t, srv.Handler, "/v1/instances/"+made.instance+"/items", f.admin, map[string]any{"title": "from the daemon"})
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := embed.Start(t.Context(), f.config())
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close(context.Background())
	same("module", read(again.Handler()), before)
	want(t, again.Handler(), http.StatusOK, "GET", "/v1/items/"+late, f.reader, nil)
}

func TestEmbedPortableDatabaseReopen(t *testing.T) {
	t.Parallel()
	f := newFort("solo", filepath.Join(t.TempDir(), "flow.db"))
	startAll(t, f)
	checkReopen(t, f)
}

func TestReloadPolicy(t *testing.T) {
	t.Parallel()
	f := newFort("solo", filepath.Join(t.TempDir(), "flow.db"))
	startAll(t, f)
	want(t, f.m.Handler(), http.StatusForbidden, "POST", "/v1/projects", f.stranger, map[string]any{"name": "x", "channel_name": "x"})

	// Another process replaces the policy.
	store, err := infra.Open(f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mgr, err := policy.NewManager(t.Context(), store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	next, err := policy.Parse([]byte(`{"flow": [{"project": "*", "principals": ["stranger-solo"], "capabilities": ["*"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Replace(t.Context(), policy.Change{Caller: policy.Caller{Name: "test", Offline: true}, Source: policy.RevisionAdminCLI}, next); err != nil {
		t.Fatal(err)
	}
	if err := f.m.ReloadPolicy(t.Context()); err != nil {
		t.Fatal(err)
	}
	create(t, f.m.Handler(), "/v1/projects", f.stranger, map[string]any{"name": "x", "channel_name": "x", "channel_already_exists": true})
	want(t, f.m.Handler(), http.StatusForbidden, "POST", "/v1/projects", f.admin, map[string]any{"name": "y", "channel_name": "y"})
}

// TestStartFails checks that a failed start leaves nothing open: each database can
// be used afterwards.
func TestStartFails(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*embed.Config){
		"no DSN":         func(c *embed.Config) { c.DatabaseDSN = " " },
		"two databases":  func(c *embed.Config) { c.DSN = "other.db" },
		"bad policy":     func(c *embed.Config) { c.PolicyContent = `{"flow": 1}` },
		"two policies":   func(c *embed.Config) { c.PolicyFile = "policy.hujson" },
		"no policy file": func(c *embed.Config) { c.PolicyContent, c.PolicyFile = "", "/nonexistent/policy.hujson" },
		"issuers alone":  func(c *embed.Config) { c.ExtraIssuers = []embed.Issuer{{URL: "https://issuer.invalid"}} },
		"secret alone":   func(c *embed.Config) { c.MediaSigningSecret = "x" },
		"two media stores": func(c *embed.Config) {
			c.MediaInDatabase, c.MediaSigningSecret, c.MediaS3 = true, "x", &embed.MediaS3Config{Endpoint: "https://s3.invalid", Bucket: "b"}
		},
		"media alone": func(c *embed.Config) { c.MediaInDatabase = true },
		"no bucket":   func(c *embed.Config) { c.MediaSigningSecret, c.MediaS3 = "x", &embed.MediaS3Config{} },
		"direct, no keys": func(c *embed.Config) {
			c.MediaSigningSecret, c.MediaS3 = "x", &embed.MediaS3Config{Endpoint: "https://s3.invalid", Bucket: "b", Direct: true}
		},
		"negative upload limit": func(c *embed.Config) { c.MediaMaxUploadBytes = -1 },
		"bad nexus url":         func(c *embed.Config) { c.Nexus = &embed.Nexus{URLs: []string{"nexus"}} },
		"bad nexus timeout":     func(c *embed.Config) { c.Nexus = &embed.Nexus{WorkerTimeout: time.Millisecond} },
		"bad OIDC CA": func(c *embed.Config) {
			c.OIDCIssuer, c.OIDCClientCAFile = "https://issuer.invalid", "/nonexistent/ca.pem"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFort("solo", filepath.Join(t.TempDir(), "flow.db"))
			cfg := f.config()
			change(&cfg)
			if m, err := embed.Start(t.Context(), cfg); err == nil || m != nil {
				t.Fatalf("Start = %v, %v", m, err)
			}
			if _, err := os.Stat(f.dsn + "-wal"); err == nil {
				t.Error("the database is still open")
			}
		})
	}
}

// inProcess answers the requests to the other services of a fort.
type inProcess map[string]http.Handler

func (p inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	h := p[r.URL.Host]
	if h == nil {
		return nil, fmt.Errorf("no service at %s", r.URL.Host)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

// TestHTTPTransport checks that the services are called through the transport,
// whether their URLs are set or come from Pylon.
func TestHTTPTransport(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	seen := map[string]string{} // host -> Authorization
	service := func(h http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen[r.URL.Host] = cmp.Or(r.Header.Get("Authorization"), seen[r.URL.Host]) // health checks send none
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			h(w, r)
		})
	}
	hive := service(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/agents" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`[{"id": "a1", "name": "agent-1", "team_id": "t1"}]`))
	})
	none := service(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	pylon := service(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"services": [{"name": "hive", "base_url": "http://hive.fort"}, {"name": "sharkfin", "base_url": "http://sharkfin.fort"}]}`))
	})
	for name, change := range map[string]func(*embed.Config){
		"direct": func(c *embed.Config) { c.HiveURL, c.SharkfinURL = "http://hive.fort", "http://sharkfin.fort" },
		"pylon":  func(c *embed.Config) { c.PylonURL = "http://pylon.fort" },
	} {
		t.Run(name, func(t *testing.T) {
			clear(seen)
			f := newFort("solo", filepath.Join(t.TempDir(), "flow.db"))
			cfg := f.config()
			cfg.ServiceToken = "svc"
			cfg.HTTPTransport = inProcess{"hive.fort": hive, "sharkfin.fort": none, "pylon.fort": pylon}
			change(&cfg)
			m, err := embed.Start(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close(context.Background())
			if body := want(t, m.Handler(), http.StatusOK, "GET", "/v1/agents", f.key(t, "admin-solo"), nil); !strings.Contains(body, "agent-1") {
				t.Errorf("agents = %s", body)
			}
			mu.Lock()
			defer mu.Unlock()
			if seen["hive.fort"] != "Bearer svc" || seen["sharkfin.fort"] == "" {
				t.Errorf("calls = %v", seen)
			}
			if _, asked := seen["pylon.fort"]; asked != (name == "pylon") {
				t.Errorf("calls = %v", seen)
			}
		})
	}
}

// TestLoopsEndWithContext checks that everything stops with the context of Start,
// and that media and Nexus can be configured.
func TestLoopsEndWithContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := newFort("solo", filepath.Join(dir, "flow.db"))
	cfg := f.config()
	cfg.MediaDir, cfg.BotKeysDir, cfg.AuditSinkFile = filepath.Join(dir, "media"), filepath.Join(dir, "keys"), filepath.Join(dir, "audit.jsonl")
	cfg.Nexus = &embed.Nexus{Token: "nxk_test", VMImage: "localhost/worker:v1"}
	cfg.HealthCheckInterval, cfg.AuditRetentionInterval, cfg.LeaseRenewerInterval = -1, -1, -1
	cfg.GitHubEventsInterval, cfg.ScheduleTickInterval, cfg.RuleScheduleInterval = -1, -1, -1
	cfg.StaleSweepInterval, cfg.ModelIssueInterval, cfg.WorkerLivenessInterval = -1, -1, -1
	cfg.GitHubSyncInterval = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m, err := embed.Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.MediaDir, ".media-signing.key")); err != nil {
		t.Error(err)
	}
	cancel()
	closing, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	if err := m.Close(closing); err != nil {
		t.Error(err)
	}
}

// verified is the state of a TLS connection with a verified client certificate.
func verified(commonName string, dnsNames ...string) *tls.ConnectionState {
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: commonName}, DNSNames: dnsNames, NotAfter: time.Now().Add(time.Hour)}
	return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
}

// TestEmbedCancelAndRestart starts modules on one database, one after the other, and
// stops them by Close alone or by ending the context first.
func TestEmbedCancelAndRestart(t *testing.T) {
	t.Parallel()
	const suffix = ".agents.example.com"
	dir := t.TempDir()
	f := newFort("solo", filepath.Join(dir, "flow.db"))
	f.admin = f.key(t, "admin-solo")
	var made records
	for i, run := range []struct {
		change func(*embed.ModuleConfig)
		mtls   bool
		cancel bool
	}{
		{change: func(*embed.ModuleConfig) {}},
		{change: func(c *embed.ModuleConfig) { c.MTLSSANSuffix = suffix }, mtls: true, cancel: true},
		{change: func(c *embed.ModuleConfig) { c.EnableMTLS, c.DSN = true, c.DatabaseDSN }, mtls: true},
		{change: func(c *embed.ModuleConfig) { c.DSN, c.DatabaseDSN = c.DatabaseDSN, "" }, cancel: true},
	} {
		cfg := f.config()
		cfg.DataDir = filepath.Join(dir, "data")
		run.change(&cfg)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m, err := embed.Start(ctx, cfg)
		if err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		defer m.Close(context.Background())
		f.m = m
		if m.Name() != "flow" || m.Prefix() != "/flow" {
			t.Errorf("name %q, prefix %q", m.Name(), m.Prefix())
		}
		made = f.fill(t) // by the first one
		for _, p := range made.paths() {
			want(t, m.Handler(), http.StatusOK, "GET", p, f.admin, nil)
		}
		if _, err := os.Stat(filepath.Join(cfg.DataDir, "media", ".media-signing.key")); err != nil {
			t.Error(err)
		}

		if h := m.MTLSHandler(); !run.mtls {
			if h != nil {
				t.Errorf("start %d: there is an mTLS handler", i)
			}
		} else {
			checkMTLS(t, h, made, f.admin, suffix, cfg.MTLSSANSuffix != "")
		}

		if run.cancel {
			cancel()
		}
		closing, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := m.Close(closing); err != nil {
			t.Errorf("close %d: %v", i, err)
		}
		if _, err := os.Stat(f.dsn + "-wal"); err == nil {
			t.Errorf("close %d: the database is still open", i)
		}
	}
}

// checkMTLS checks that h knows callers by their verified certificates only: by the
// DNS name with suffix if bySAN, else by the common name.
func checkMTLS(t *testing.T, h http.Handler, made records, key, suffix string, bySAN bool) {
	t.Helper()
	certificate := func(name string) *tls.ConnectionState {
		if bySAN {
			return verified("", name+suffix)
		}
		return verified(name)
	}
	unverified := certificate("admin-solo")
	unverified.VerifiedChains = nil
	nameless := verified("", "admin-solo.example.org")
	if bySAN {
		nameless = verified("admin-solo", "admin-solo.example.org")
	}
	project := "/v1/projects/" + made.project
	for _, tc := range []struct {
		name, path, key string
		state           *tls.ConnectionState
		want            int
	}{
		{"no TLS", project, "", nil, http.StatusUnauthorized},
		{"no certificate", project, "", &tls.ConnectionState{}, http.StatusUnauthorized},
		{"a key", project, key, &tls.ConnectionState{}, http.StatusUnauthorized},
		{"unverified", project, "", unverified, http.StatusUnauthorized},
		{"no name", project, "", nameless, http.StatusUnauthorized},
		{"admin", project, "", certificate("admin-solo"), http.StatusOK},
		{"stranger", project, "", certificate("stranger-solo"), http.StatusForbidden},
		{"public path", "/healthz", "", nil, http.StatusOK},
	} {
		r := httptest.NewRequest("GET", tc.path, nil)
		r.TLS = tc.state
		if tc.key != "" {
			r.Header.Set("Authorization", "Bearer "+tc.key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("mTLS, %s: %d, want %d: %s", tc.name, w.Code, tc.want, w.Body)
		}
	}
}
