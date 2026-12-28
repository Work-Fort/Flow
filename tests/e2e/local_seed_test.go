// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const (
	seedHumanSub  = "6f1c0000-0000-4000-8000-000000000001"
	seedPeerKey   = "sfk_e2epeeradminkey"
	seedWorkerImg = "e2e-openai-worker"
	seedModelKey  = "sk-e2e-model-key"
	seedProxyPass = "e2e-proxy-password"
)

// localEngine is the part of the Docker Engine API that one worker at a time
// needs, next to one provider test at a time. It keeps what was copied into the
// worker's container.
type localEngine struct {
	mu      sync.Mutex
	image   string
	env     []string
	hosts   []string
	secrets map[string]string // by path
	owners  map[string]int    // user IDs by path
	started bool

	starts    int
	exitCode  *int                         // set once the worker has exited
	volumes   map[string]int               // number of the creation, by name
	volLabels map[string]map[string]string // by name
	created   int                          // volumes created so far
	mounts    []string                     // the worker's, as source:target
	owned     map[string]int               // user IDs of the worker's directories, by path

	// inits are the sign-in volumes that a container, which never ran, gave
	// to the worker's user, as path:uid. initLive is such a container.
	inits    []string
	initLive bool

	test     *providerTestContainer // nil when there is none
	tests    []*providerTestContainer
	testCode *int // exit code of the next tests; nil keeps them running
	noImage  bool

	// tokens maps an account's folder on the host to when its token was
	// renewed, nil before the sign-in. binds are the bind mounts of the worker,
	// and of the container that last looked for a token.
	tokens            map[string]*time.Time
	binds, checkBinds []engineMount
}

type engineMount struct {
	Type, Source, Target string
	ReadOnly             bool
}

// bindMounts returns the bind mounts among mounts, and the first whose folder is
// not in tokens.
func bindMounts(mounts []engineMount, tokens map[string]*time.Time) (binds []engineMount, missing string) {
	for _, m := range mounts {
		if m.Type != "bind" {
			continue
		}
		binds = append(binds, m)
		if _, ok := tokens[m.Source]; !ok && missing == "" {
			missing = m.Source
		}
	}
	return binds, missing
}

// replyTokenStat answers a HEAD for the sign-in file, of ChatGPT or Claude, in
// one of binds.
func replyTokenStat(w http.ResponseWriter, r *http.Request, binds []engineMount, tokens map[string]*time.Time) {
	for _, m := range binds {
		file := r.URL.Query().Get("path")
		if at := tokens[m.Source]; at != nil && (file == m.Target+"/access-token" || file == m.Target+"/.credentials.json") {
			b, _ := json.Marshal(map[string]any{"name": "access-token", "size": 10, "mtime": at})
			w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(b))
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

func (e *localEngine) setToken(folder string, at *time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.tokens == nil {
		e.tokens = map[string]*time.Time{}
	}
	e.tokens[folder] = at
}

// providerTestContainer is the container of one provider test.
type providerTestContainer struct {
	Image      string
	Cmd        []string
	Env        []string
	Labels     map[string]string
	HostConfig struct{ Mounts []any }

	files   map[string]string // by path
	started bool
}

const testLabel = "dev.workfort.provider-test"

// serveTest answers requests about the provider test, whose ID is tid. The
// caller holds mu.
func (e *localEngine) serveTest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if e.test == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"no such container"}`)
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/archive"):
		for tr := tar.NewReader(r.Body); ; {
			h, err := tr.Next()
			if err != nil {
				return
			}
			if data, _ := io.ReadAll(tr); h.Typeflag == tar.TypeReg {
				e.test.files["/"+h.Name] = string(data)
			}
		}
	case strings.HasSuffix(r.URL.Path, "/start"):
		e.test.started = true
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(r.URL.Path, "/wait"):
		if code := e.testCode; code != nil {
			_, _ = fmt.Fprintf(w, `{"StatusCode":%d}`, *code)
			return
		}
		e.mu.Unlock()
		<-r.Context().Done()
		e.mu.Lock()
	case r.Method == http.MethodDelete:
		e.test = nil
		w.WriteHeader(http.StatusNoContent)
	}
}

// testing returns the running provider test, if any.
func (e *localEngine) testing() *providerTestContainer {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.test == nil || !e.test.started {
		return nil
	}
	return e.test
}

// exit ends the running worker.
func (e *localEngine) exit(code int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.exitCode = &code
}

// state returns the number of starts so far, the model key of the last one and
// the volumes.
func (e *localEngine) state() (starts int, modelKey string, volumes map[string]int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.starts, e.secrets["/run/workfort/provider/api-key"], maps.Clone(e.volumes)
}

func startLocalEngine(t *testing.T) (*localEngine, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "eng") // socket paths must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	e := &localEngine{volumes: map[string]int{}, volLabels: map[string]map[string]string{}}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: e}}
	srv.Start()
	t.Cleanup(srv.Close)
	return e, sock
}

func (e *localEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	reply := func(code int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
	switch path := r.URL.Path; {
	case path == "/_ping":
		reply(http.StatusOK, "OK")
	case strings.HasPrefix(path, "/images/") && e.noImage:
		reply(http.StatusNotFound, `{"message":"no such image"}`)
	case strings.HasPrefix(path, "/containers/tid") || (e.test != nil && strings.HasPrefix(path, "/containers/"+e.test.Labels[testLabel])):
		e.serveTest(w, r)
	case strings.HasPrefix(path, "/images/"):
		reply(http.StatusOK, `{"Config":{"User":"1000:1000"}}`)
	case path == "/volumes/create":
		var b struct {
			Name   string
			Labels map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		if e.volumes[b.Name] == 0 {
			e.created++
			e.volumes[b.Name] = e.created
			e.volLabels[b.Name] = b.Labels
		}
		reply(http.StatusCreated, `{}`)
	case path == "/volumes" && r.Method == http.MethodGet:
		var f struct{ Label []string }
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &f)
		list := []map[string]any{}
		for name, labels := range e.volLabels {
			match := true
			for _, l := range f.Label {
				k, v, hasValue := strings.Cut(l, "=")
				got, ok := labels[k]
				match = match && ok && (!hasValue || got == v)
			}
			if _, exists := e.volumes[name]; match && exists {
				list = append(list, map[string]any{"Name": name, "Labels": labels})
			}
		}
		body, _ := json.Marshal(map[string]any{"Volumes": list})
		reply(http.StatusOK, string(body))
	case path == "/containers/json":
		var f struct{ Volume []string }
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &f)
		list := []map[string]any{}
		switch {
		case len(f.Volume) > 0:
			for _, m := range e.mounts {
				if e.started && strings.HasPrefix(m, f.Volume[0]+":") {
					list = append(list, map[string]any{"Id": "cid", "Names": []string{"/worker"}})
				}
			}
		case e.test != nil && strings.Contains(r.URL.Query().Get("filters"), testLabel):
			list = append(list, map[string]any{"Id": "tid", "Labels": e.test.Labels})
		}
		body, _ := json.Marshal(list)
		reply(http.StatusOK, string(body))
	case path == "/containers/create" && strings.HasPrefix(r.URL.Query().Get("name"), "workfort-signin-init-"):
		e.initLive = true
		reply(http.StatusCreated, `{"Id":"iid"}`)
	case path == "/containers/iid/archive":
		for tr := tar.NewReader(r.Body); ; {
			h, err := tr.Next()
			if err != nil {
				break
			}
			e.inits = append(e.inits, fmt.Sprintf("/%s:%d", h.Name, h.Uid))
		}
		reply(http.StatusOK, `{}`)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/workfort-signin-init-"):
		e.initLive = false
		w.WriteHeader(http.StatusNoContent)
	case path == "/containers/create" && strings.HasPrefix(r.URL.Query().Get("name"), "workfort-provider-test-"):
		e.test = &providerTestContainer{files: map[string]string{}}
		_ = json.NewDecoder(r.Body).Decode(e.test)
		e.tests = append(e.tests, e.test)
		reply(http.StatusCreated, `{"Id":"tid"}`)
	case strings.HasPrefix(r.URL.Query().Get("name"), "workfort-account-check-"):
		var b struct {
			HostConfig struct{ Mounts []engineMount }
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		e.checkBinds, _ = bindMounts(b.HostConfig.Mounts, e.tokens)
		reply(http.StatusCreated, `{"Id":"kid"}`)
	case r.Method == http.MethodHead && path == "/containers/kid/archive":
		replyTokenStat(w, r, e.checkBinds, e.tokens)
	case r.Method == http.MethodHead && path == "/containers/cid/archive":
		replyTokenStat(w, r, e.binds, e.tokens)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/workfort-account-check-"):
		w.WriteHeader(http.StatusNoContent)
	case path == "/containers/create":
		var b struct {
			Image      string
			Env        []string
			HostConfig struct {
				ExtraHosts []string
				Mounts     []engineMount
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		e.image, e.env, e.hosts, e.mounts = b.Image, b.Env, b.HostConfig.ExtraHosts, nil
		var missing string
		if e.binds, missing = bindMounts(b.HostConfig.Mounts, e.tokens); missing != "" {
			reply(http.StatusBadRequest, `{"message":"invalid mount config for type \"bind\": bind source path does not exist: `+missing+`"}`)
			return
		}
		for _, m := range b.HostConfig.Mounts {
			e.mounts = append(e.mounts, m.Source+":"+m.Target)
		}
		reply(http.StatusCreated, `{"Id":"cid"}`)
	case path == "/containers/cid/archive":
		e.secrets, e.owners, e.owned = map[string]string{}, map[string]int{}, map[string]int{}
		tr := tar.NewReader(r.Body)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			data, _ := io.ReadAll(tr)
			if h.Typeflag == tar.TypeDir {
				e.owned["/"+h.Name] = h.Uid
			}
			e.secrets["/"+h.Name], e.owners["/"+h.Name] = string(data), h.Uid
		}
		reply(http.StatusOK, `{}`)
	case path == "/containers/cid/start":
		e.started, e.exitCode = true, nil
		e.starts++
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/volumes/"):
		name := strings.TrimPrefix(path, "/volumes/")
		if e.volumes[name] == 0 {
			reply(http.StatusNotFound, `{"message":"no such volume"}`)
			return
		}
		b, _ := json.Marshal(map[string]any{"Name": name, "Labels": e.volLabels[name]})
		reply(http.StatusOK, string(b))
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/volumes/"):
		name := strings.TrimPrefix(path, "/volumes/")
		if e.started && slices.ContainsFunc(e.mounts, func(m string) bool { return strings.HasPrefix(m, name+":") }) {
			reply(http.StatusConflict, `{"message":"volume is in use"}`)
			return
		}
		delete(e.volumes, name)
		delete(e.volLabels, name)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(path, "/stop") && e.started:
		w.WriteHeader(http.StatusNotModified)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/") && e.started:
		e.started = false
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/json") && e.started && e.exitCode != nil:
		reply(http.StatusOK, fmt.Sprintf(`{"Id":"cid","State":{"Status":"exited","ExitCode":%d}}`, *e.exitCode))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/json") && e.started:
		reply(http.StatusOK, `{"Id":"cid","State":{"Status":"running","Running":true}}`)
	default:
		reply(http.StatusNotFound, `{"message":"no such object"}`)
	}
}

func (e *localEngine) running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started
}

// peerStub is every peer's /v1/api-keys API, and records the runtime each mint
// request names, by path. Other requests go to Combine's Git endpoint and to
// Sharkfin.
type peerStub struct {
	git, sharkfin http.Handler

	mu       sync.Mutex
	mints    map[string]string
	keyCalls int // requests to the key APIs

	// candidates is Hive's answer about accounts, for agents that it knows
	// because a key was minted; without it, Hive has no such endpoint.
	candidates string
	asked      []string        // agents, in order
	known      map[string]bool // principals of the keys minted on Hive
}

func (p *peerStub) resolve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Agent string `json:"agent"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, body.Agent)
	if p.candidates == "" || !p.known[body.Agent] {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = io.WriteString(w, p.candidates)
}

func (p *peerStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Like the real services, which take their own keys only as bearer tokens.
	if r.Header.Get("Authorization") != "Bearer "+seedPeerKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !strings.Contains(r.URL.Path, "/v1/api-keys") {
		mux := http.NewServeMux()
		mux.Handle("/combine/", http.StripPrefix("/combine", p.git))
		mux.HandleFunc("POST /hive/v1/profiles/resolve-candidates", p.resolve)
		mux.Handle("/sharkfin/", http.StripPrefix("/sharkfin", p.sharkfin))
		mux.ServeHTTP(w, r)
		return
	}
	p.mu.Lock()
	p.keyCalls++
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		_, _ = io.WriteString(w, `[]`)
		return
	}
	var body struct {
		Principal string `json:"principal"`
		Runtime   string `json:"runtime"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	p.mu.Lock()
	p.mints[r.URL.Path] = body.Runtime
	if r.URL.Path == "/hive/v1/api-keys" {
		if p.known == nil {
			p.known = map[string]bool{}
		}
		p.known[body.Principal] = true
	}
	p.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, `{"key":"peer-worker-key"}`)
}

func writeLocalSeed(t *testing.T, issuer, peerURL string, identities ...map[string]any) string {
	t.Helper()
	if identities == nil {
		identities = []map[string]any{}
	}
	peer := func(path string) map[string]any {
		return map[string]any{"base_url": peerURL + path, "admin_key": seedPeerKey, "worker_scopes": []string{"s"}}
	}
	data, err := json.Marshal(map[string]any{
		"schema": "workfort.local-seed/v1", "service": "flow", "generated_at": "2026-12-14T00:00:00Z",
		"oidc":          map[string]any{"issuer": issuer, "jwks_url": issuer + "/jwks", "audience": "workfort-local", "client_id": "workfort-app"},
		"human":         map[string]any{"sub": seedHumanSub, "username": "localuser", "role": "super_admin"},
		"identities":    identities,
		"worker_policy": map[string]any{"principal_prefix": "local-worker-", "role": "local-worker"},
		"peers":         map[string]any{"sharkfin": peer("/sharkfin/api"), "hive": peer("/hive"), "combine": peer("/combine/api")},
		"config":        map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, data, 0o400); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLocalSeed_FirstStartToWorker(t *testing.T) {
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	chat := harness.NewFakeSharkfin()
	chatURL, stopChat := chat.Start()
	defer stopChat()
	chatTarget, err := url.Parse(chatURL)
	if err != nil {
		t.Fatal(err)
	}
	peer := &peerStub{git: repo.Handler(t), sharkfin: httputil.NewSingleHostReverseProxy(chatTarget), mints: map[string]string{}}
	peerSrv := httptest.NewServer(peer)
	defer peerSrv.Close()
	engine, sock := startLocalEngine(t)
	seedPath := writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL)
	state := t.TempDir()

	// The empty flags undo the harness defaults: everything comes from the seed.
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+state),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=",
			"--worker-runtime=local", "--seed-file", seedPath, "--local-engine-socket", sock, "--local-native-worker-image", seedWorkerImg))
	defer env.Cleanup(t)

	as := func(sub, username string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(sub, username, "workfort-local", nil))
	}
	human := as(seedHumanSub, "localuser")

	var view policyView
	expect(t, human, http.StatusOK, "GET", "/v1/policy", nil, &view)
	if view.Source != "database" || view.Revision != 1 {
		t.Fatalf("policy after the first start: %+v", view)
	}
	expect(t, harness.NewClientNoAuth(env.Daemon.BaseURL()), http.StatusUnauthorized, "GET", "/v1/templates", nil, nil)
	// Neither the human's username nor a worker-like one grants anything.
	expect(t, as("sub-2", "localuser"), http.StatusForbidden, "GET", "/v1/templates", nil, nil)
	expect(t, as("sub-3", "local-worker-x"), http.StatusForbidden, "GET", "/v1/templates", nil, nil)
	expect(t, harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "other", nil)),
		http.StatusUnauthorized, "GET", "/v1/templates", nil, nil)

	// From here on, the seed is gone.
	if err := os.Remove(seedPath); err != nil {
		t.Fatal(err)
	}
	env.Daemon.Restart(t)
	expect(t, human, http.StatusOK, "GET", "/v1/policy", nil, &view)
	if view.Revision != 1 {
		t.Fatalf("policy after the restart: %+v", view)
	}

	var inst, item struct {
		ID string `json:"id"`
	}
	expect(t, human, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "local", "name": "local",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{}},
			{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
		},
	}, &inst)
	expect(t, human, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "before"}, &item)
	moveItem(t, human, item.ID, "trn_df_start")

	// Without a provider the item waits; adding one starts its worker.
	eventually(t, "waiting for a provider", func() bool {
		var w struct {
			State string `json:"state"`
		}
		expect(t, human, http.StatusOK, "GET", "/v1/items/"+item.ID+"/worker", nil, &w)
		return w.State == "waiting_for_provider"
	})
	if engine.running() {
		t.Fatal("a worker started without a provider")
	}
	inGeneral := func(n int, text string) {
		t.Helper()
		eventually(t, "a notice", func() bool { return len(chat.Messages()) >= n })
		if m := chat.Messages(); len(m) != n || m[n-1].Channel != "general" || !strings.Contains(m[n-1].Body, text) {
			t.Fatalf("messages = %+v, want %d, the last one in general with %q", m, n, text)
		}
	}
	inGeneral(1, "is waiting")
	// The seeded key may not create channels: a new project asks for none.
	expect(t, human, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "app", "channel_name": "app"}, nil)
	if c := chat.Channels(); len(c) != 0 {
		t.Errorf("channels created for a project: %+v", c)
	}
	// The proxy does not exist: everything that still works goes around it.
	_, _, caPath := writeE2ETestCA(t, t.TempDir(), "company")
	ca, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL, extraCA := "http://e2e:"+seedProxyPass+"@proxy.invalid:3128", string(ca)
	var network map[string]any
	expect(t, human, http.StatusOK, "PUT", "/v1/agent-network", map[string]any{
		"https_proxy": proxyURL, "no_proxy": "intranet.example", "ca_bundle": extraCA,
	}, &network)
	expect(t, human, http.StatusOK, "GET", "/v1/agent-network", nil, &network)
	if network["https_proxy"] != "http://proxy.invalid:3128" || network["https_proxy_has_credentials"] != true || network["http_proxy"] != "" || network["ca_bundle"] != extraCA {
		t.Errorf("network settings = %v", network)
	}
	var provider map[string]any
	expect(t, human, http.StatusCreated, "POST", "/v1/agent-providers", map[string]any{
		"name": "e2e", "kind": "openai_compatible", "model": "qwen", "base_url": "http://localhost:11434/v1", "secret": seedModelKey,
	}, &provider)
	if provider["has_secret"] != true || strings.Contains(fmt.Sprint(provider), seedModelKey) {
		t.Errorf("provider = %v", provider)
	}
	eventually(t, "worker start", engine.running)

	engine.mu.Lock()
	workerKey, workerEnv, secrets := engine.secrets["/run/workfort/keys/flow"], engine.env, len(engine.secrets)
	modelKey, image, hosts := engine.secrets["/run/workfort/provider/api-key"], engine.image, engine.hosts
	proxyFile, caFile := engine.secrets["/run/workfort/network/proxy.env"], engine.secrets["/run/workfort/network/extra-ca.pem"]
	proxyOwner, caOwner := engine.owners["/run/workfort/network/proxy.env"], engine.owners["/run/workfort/network/extra-ca.pem"]
	engine.mu.Unlock()
	if want := "HTTPS_PROXY=" + proxyURL + "\nNO_PROXY=intranet.example,localhost,127.0.0.1,::1,host.docker.internal,host.containers.internal,flow\n"; proxyFile != want {
		t.Errorf("proxy.env = %q, want %q", proxyFile, want)
	}
	if caFile != extraCA || proxyOwner != 1000 || caOwner != 1000 {
		t.Errorf("extra-ca.pem = %q; owners %d and %d", caFile, proxyOwner, caOwner)
	}
	if !strings.HasPrefix(workerKey, "flk_") || secrets != 11 { // 5 keys, 2 network files, 4 directories
		t.Fatalf("worker received %d secret entries; has a flow key: %v", secrets, workerKey != "")
	}
	if modelKey != seedModelKey || image != seedWorkerImg || !slices.Equal(hosts, []string{"host.docker.internal:host-gateway"}) {
		t.Errorf("image = %q, hosts = %v, received the model key: %v", image, hosts, modelKey == seedModelKey)
	}
	for _, key := range []string{seedModelKey, seedPeerKey, seedProxyPass, "proxy.invalid", workerKey, "peer-worker-key"} {
		if strings.Contains(strings.Join(workerEnv, "\n"), key) {
			t.Error("the worker's environment reveals a key")
		}
	}
	for _, want := range []string{
		"ADJUTANT_RUNTIME=adjutant-native",
		"ADJUTANT_PROVIDER=openai-compatible", "ADJUTANT_NATIVE_BASE_URL=http://localhost:11434/v1", "ADJUTANT_NATIVE_MODEL=qwen",
		"ADJUTANT_NATIVE_API_KEY_FILE=/run/workfort/provider/api-key", "ADJUTANT_LOCAL_MODE=true",
		"ADJUTANT_PROXY_FILE=/run/workfort/network/proxy.env", "ADJUTANT_EXTRA_CA_FILE=/run/workfort/network/extra-ca.pem",
		"SHARKFIN_URL=" + peerSrv.URL + "/sharkfin", "HIVE_URL=" + peerSrv.URL + "/hive", "COMBINE_URL=" + peerSrv.URL + "/combine",
		"FLOW_TOKEN_FILE=/run/workfort/keys/flow", "SHARKFIN_TOKEN_FILE=/run/workfort/keys/sharkfin",
		"HIVE_TOKEN_FILE=/run/workfort/keys/hive", "COMBINE_TOKEN_FILE=/run/workfort/keys/combine",
		"SHARKFIN_DAEMON=" + peerSrv.URL + "/sharkfin", "GIT_CONFIG_KEY_1=credential." + peerSrv.URL + "/combine.helper",
	} {
		if !slices.Contains(workerEnv, want) {
			t.Errorf("worker env %v lacks %s", workerEnv, want)
		}
	}
	peer.mu.Lock()
	mints := maps.Clone(peer.mints)
	peer.mu.Unlock()
	if want := map[string]string{"/combine/api/v1/api-keys": "", "/hive/v1/api-keys": "native", "/sharkfin/api/v1/api-keys": ""}; !maps.Equal(mints, want) {
		t.Errorf("runtimes by mint path = %v, want %v", mints, want)
	}

	worker := harness.NewClient(env.Daemon.BaseURL(), workerKey)
	var got struct {
		Title string `json:"title"`
	}
	expect(t, worker, http.StatusOK, "GET", "/v1/items/"+item.ID, nil, nil)
	expect(t, worker, http.StatusOK, "PATCH", "/v1/items/"+item.ID, map[string]any{"title": "after"}, nil)
	expect(t, human, http.StatusOK, "GET", "/v1/items/"+item.ID, nil, &got)
	if got.Title != "after" {
		t.Errorf("title = %q", got.Title)
	}
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/keys", nil},
		{"POST", "/v1/keys", map[string]any{"name": "k", "principal": "local-worker-x"}},
		{"GET", "/v1/policy", nil},
		{"GET", "/v1/agent-providers", nil},
		{"POST", "/v1/agent-providers", map[string]any{"name": "x"}},
		{"GET", "/v1/agent-network", nil},
		{"PUT", "/v1/agent-network", map[string]any{}},
		{"POST", "/v1/policy/groups/g/members", map[string]any{"principals": []string{"x"}}},
		{"POST", "/v1/policy/rules", map[string]any{"project": "*", "principals": []string{"x"}, "capabilities": []string{"*"}}},
	} {
		expect(t, worker, http.StatusForbidden, c.method, c.path, c.body, nil)
	}

	// Without Pylon, Flow stays closed, and keys keep working.
	jwks.Stop()
	env.Daemon.Restart(t)
	expect(t, harness.NewClientNoAuth(env.Daemon.BaseURL()), http.StatusUnauthorized, "GET", "/v1/templates", nil, nil)
	expect(t, human, http.StatusUnauthorized, "GET", "/v1/templates", nil, nil)
	expect(t, worker, http.StatusOK, "GET", "/v1/items/"+item.ID, nil, nil)

	// The worker hands in its item. Flow's connections to Combine and Sharkfin
	// still come from the seed, which is long gone.
	expect(t, worker, http.StatusOK, "PATCH", "/v1/items/"+item.ID, map[string]any{"fields_patch": map[string]any{"combine_branch": "feat/w"}}, nil)
	moveItem(t, worker, item.ID, "trn_df_review")
	inGeneral(2, "is ready for review")

	// The daemon logs to stderr by default (--log-output=auto).
	logs := env.Daemon.Logs()
	if len(logs) == 0 {
		t.Fatal("the daemon logged nothing to stderr")
	}
	if !bytes.Contains(logs, []byte("seed imported")) {
		t.Error("the import was not logged")
	}
	for _, secret := range []string{seedPeerKey, workerKey, seedModelKey, seedProxyPass, "proxy.invalid"} {
		if bytes.Contains(logs, []byte(secret)) {
			t.Error("the log reveals a key")
		}
	}
}

func TestLocalMode_RefusesToStartWithoutPolicy(t *testing.T) {
	dir := t.TempDir()
	binary := os.Getenv("FLOW_BINARY")
	if binary == "" {
		binary = "../../build/flow"
	}
	cmd := exec.Command(binary, "daemon", "--worker-runtime=local", "--port=0",
		"--seed-file", filepath.Join(dir, "absent.json"), "--db", filepath.Join(dir, "flow.db"))
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !bytes.Contains(out, []byte("refusing to start")) {
		t.Fatalf("err = %v, output: %s", err, out)
	}
	if bytes.Contains(out, []byte("listening")) {
		t.Error(fmt.Sprint("a listener was opened: ", string(out)))
	}
}
