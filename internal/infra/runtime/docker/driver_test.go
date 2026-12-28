// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	testItem      = "wi_be027755"
	testContainer = "workfort-adjutant-wi_be027755"
	testVolume    = "workfort-ws-wi_be027755"
	testImage     = "ghcr.io/work-fort/adjutant-acp@sha256:abc"
)

type fakeContainer struct {
	id      string
	status  string
	body    createContainerBody
	raw     string
	archive []byte
}

// fakeEngine is a stateful in-process Docker Engine API on a Unix socket.
type fakeEngine struct {
	mu         sync.Mutex
	imageUser  string
	containers map[string]*fakeContainer // by name
	volumes    map[string]map[string]string
	calls      []string
	// fail maps "METHOD /path-prefix" to the status to answer with.
	fail   map[string]int
	nextID int
	logs   []byte
	// stopLog is what a container prints when it is asked to stop; stopGrace is
	// the grace period of the last stop.
	stopLog   []byte
	stopGrace string
	// hang is the prefix of the calls that get no answer until release closes.
	hang    string
	release chan struct{}
	// wait is the answer to a wait for a container; empty leaves it running.
	wait string
	// strictVolumes refuses to remove a volume that a container mounts, as
	// real engines do.
	strictVolumes bool
	// host maps the folders on the host to the token file in them, nil if there
	// is none. lateBinds reports a missing folder at the start, like Podman.
	host map[string]*fileStat
	// hostFile is the name of that file by folder; access-token if absent.
	hostFile  map[string]string
	lateBinds bool
	// podman behaves like Podman's Docker API: creating a container makes the
	// missing folder of a bind mount, and a volume is also found by the
	// beginning of its name if no other one matches.
	podman bool
	// files are the regular files in volumes, by volume and path in it. rmExit
	// is the exit code of a container that runs rm.
	files  map[string]map[string]bool
	rmExit int
	// imageID is what testImage stands for. layer is the tar of /state of
	// containers without a volume there.
	imageID string
	layer   []byte
}

// volumeFile returns the volume that c has at file, and file's path in it.
func (c *fakeContainer) volumeFile(file string) (volume, rel string) {
	best := ""
	for _, m := range c.body.HostConfig.Mounts {
		if m.Type == "volume" && strings.HasPrefix(file, m.Target+"/") && len(m.Target) > len(best) {
			best, volume, rel = m.Target, m.Source, strings.TrimPrefix(file, m.Target+"/")
		}
	}
	return volume, rel
}

// putFile puts a file into a volume.
func (f *fakeEngine) putFile(volume, rel string) {
	if f.files == nil {
		f.files = map[string]map[string]bool{}
	}
	if f.files[volume] == nil {
		f.files[volume] = map[string]bool{}
	}
	f.files[volume][rel] = true
}

// volume returns the name of the volume that the engine finds for name.
func (f *fakeEngine) volume(name string) (string, bool) {
	if _, ok := f.volumes[name]; ok || !f.podman {
		return name, ok
	}
	var found []string
	for v := range f.volumes {
		if strings.HasPrefix(v, name) {
			found = append(found, v)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return found[0], true
}

// missingBind returns the source of a bind mount that is not on the host.
func (f *fakeEngine) missingBind(c *fakeContainer) string {
	for _, m := range c.body.HostConfig.Mounts {
		if _, ok := f.host[m.Source]; m.Type == "bind" && !ok {
			return m.Source
		}
	}
	return ""
}

// mounts reports whether c mounts volume.
func (c *fakeContainer) mounts(volume string) bool {
	return slices.ContainsFunc(c.body.HostConfig.Mounts, func(m mount) bool { return m.Source == volume })
}

// matchLabels reports whether labels has every filter ("key" or "key=value").
func matchLabels(labels map[string]string, filters []string) bool {
	for _, l := range filters {
		k, v, hasValue := strings.Cut(l, "=")
		got, ok := labels[k]
		if !ok || (hasValue && got != v) {
			return false
		}
	}
	return true
}

func (f *fakeEngine) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func newFakeEngine(t *testing.T) (*fakeEngine, string) {
	t.Helper()
	// Not t.TempDir(): socket paths are limited to about 100 bytes.
	dir, err := os.MkdirTemp("", "eng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeEngine{imageUser: "1000:1001", containers: map[string]*fakeContainer{}, volumes: map[string]map[string]string{}, fail: map[string]int{}, release: make(chan struct{})}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: f.handler()}}
	srv.Start()
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(f.release) }) // first, or Close waits for hanging calls
	return f, sock
}

func (f *fakeEngine) find(ref string) (string, *fakeContainer) {
	for name, c := range f.containers {
		if name == ref || c.id == ref {
			return name, c
		}
	}
	return "", nil
}

func (f *fakeEngine) handler() http.Handler {
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func(w http.ResponseWriter) { reply(w, 404, map[string]string{"message": "no such object"}) }
	withContainer := func(h func(w http.ResponseWriter, r *http.Request, name string, c *fakeContainer)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			name, c := f.find(r.PathValue("ref"))
			if c == nil {
				notFound(w)
				return
			}
			h(w, r, name, c)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_ping", func(w http.ResponseWriter, _ *http.Request) {
		if f.podman {
			w.Header().Set("Libpod-Api-Version", "5.4.2")
		}
		fmt.Fprint(w, "OK")
	})
	mux.HandleFunc("POST /v4.0.0/libpod/containers/create", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Name   string
			Labels map[string]string
			Mounts []struct{ Type, Source, Destination string }
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		for _, m := range b.Mounts {
			if _, ok := f.host[m.Source]; !ok {
				reply(w, 500, map[string]string{"message": "statfs " + m.Source + ": no such file or directory"})
				return
			}
		}
		f.seed(b.Name, "created", b.Labels)
		reply(w, 201, map[string]string{"Id": f.containers[b.Name].id})
	})
	mux.HandleFunc("GET /images/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") != testImage+"/json" {
			notFound(w)
			return
		}
		reply(w, 200, map[string]any{"Id": f.imageID, "Config": map[string]string{"User": f.imageUser}})
	})
	mux.HandleFunc("POST /volumes/create", func(w http.ResponseWriter, r *http.Request) {
		var b createVolumeBody
		_ = json.NewDecoder(r.Body).Decode(&b)
		if _, ok := f.volumes[b.Name]; !ok { // an existing volume stays as it is
			f.volumes[b.Name] = b.Labels
		}
		reply(w, 201, map[string]any{"Name": b.Name, "Labels": f.volumes[b.Name]})
	})
	mux.HandleFunc("GET /volumes/{name}", func(w http.ResponseWriter, r *http.Request) {
		name, ok := f.volume(r.PathValue("name"))
		if !ok {
			notFound(w)
			return
		}
		reply(w, 200, map[string]any{"Name": name, "Labels": f.volumes[name]})
	})
	mux.HandleFunc("GET /volumes", func(w http.ResponseWriter, r *http.Request) {
		var filters struct{ Label []string }
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
		out := []map[string]any{}
		for name, labels := range f.volumes {
			if matchLabels(labels, filters.Label) {
				out = append(out, map[string]any{"Name": name, "Labels": labels})
			}
		}
		reply(w, 200, map[string]any{"Volumes": out})
	})
	mux.HandleFunc("DELETE /volumes/{name}", func(w http.ResponseWriter, r *http.Request) {
		name, ok := f.volume(r.PathValue("name"))
		if !ok {
			notFound(w)
			return
		}
		if f.strictVolumes {
			for _, c := range f.containers {
				if c.mounts(name) {
					reply(w, 409, map[string]string{"message": "volume is in use"})
					return
				}
			}
		}
		delete(f.volumes, name)
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		var filters struct{ Label, Volume []string }
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
		out := []map[string]any{}
		for name, c := range f.containers {
			match := (c.status == "running" || r.URL.Query().Get("all") == "1") && matchLabels(c.body.Labels, filters.Label)
			for _, v := range filters.Volume {
				match = match && c.mounts(v)
			}
			if match {
				out = append(out, map[string]any{"Id": c.id, "Names": []string{"/" + name}, "Labels": c.body.Labels})
			}
		}
		reply(w, 200, out)
	})
	mux.HandleFunc("POST /containers/create", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if f.containers[name] != nil {
			reply(w, 409, map[string]string{"message": "name in use"})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		f.nextID++
		c := &fakeContainer{id: fmt.Sprintf("cid%d", f.nextID), status: "created", raw: string(raw)}
		_ = json.Unmarshal(raw, &c.body)
		if src := f.missingBind(c); src != "" && f.podman {
			f.host[src] = nil
		} else if src != "" && !f.lateBinds {
			reply(w, 400, map[string]string{"message": `invalid mount config for type "bind": bind source path does not exist: ` + src})
			return
		}
		f.containers[name] = c
		reply(w, 201, map[string]string{"Id": c.id})
	})
	mux.HandleFunc("GET /containers/{ref}/json", withContainer(func(w http.ResponseWriter, _ *http.Request, _ string, c *fakeContainer) {
		mounts := []map[string]string{}
		for _, m := range c.body.HostConfig.Mounts {
			mounts = append(mounts, map[string]string{"Type": m.Type, "Name": m.Source, "Destination": m.Target})
		}
		reply(w, 200, map[string]any{"Id": c.id, "Mounts": mounts, "Config": map[string]any{"Labels": c.body.Labels}, "State": map[string]any{
			"Status": c.status, "Running": c.status == "running", "ExitCode": 3,
			"StartedAt": "2026-12-15T01:02:03.5Z", "FinishedAt": "0001-01-01T00:00:00Z",
		}})
	}))
	mux.HandleFunc("PUT /containers/{ref}/archive", withContainer(func(w http.ResponseWriter, r *http.Request, _ string, c *fakeContainer) {
		if (c.status != "created" && c.status != "running") || r.URL.Query().Get("path") != "/" {
			reply(w, 400, map[string]string{"message": "bad archive request"})
			return
		}
		archive, _ := io.ReadAll(r.Body)
		if c.status == "created" {
			c.archive = archive
		}
		for tr := tar.NewReader(bytes.NewReader(archive)); ; {
			h, err := tr.Next()
			if err != nil {
				break
			}
			if vol, rel := c.volumeFile("/" + h.Name); h.Typeflag == tar.TypeReg && vol != "" {
				f.putFile(vol, rel)
			}
		}
	}))
	mux.HandleFunc("GET /containers/{ref}/archive", withContainer(func(w http.ResponseWriter, r *http.Request, _ string, _ *fakeContainer) {
		if f.layer == nil || r.URL.Query().Get("path") != runnerDataMount {
			notFound(w)
			return
		}
		_, _ = w.Write(f.layer)
	}))
	mux.HandleFunc("HEAD /containers/{ref}/archive", withContainer(func(w http.ResponseWriter, r *http.Request, _ string, c *fakeContainer) {
		if vol, rel := c.volumeFile(r.URL.Query().Get("path")); f.files[vol][rel] {
			w.Header().Set(pathStatHeader, base64.StdEncoding.EncodeToString([]byte(`{"size":1}`)))
			return
		}
		for _, m := range c.body.HostConfig.Mounts {
			name := cmp.Or(f.hostFile[m.Source], "access-token")
			if tok := f.host[m.Source]; tok != nil && r.URL.Query().Get("path") == m.Target+"/"+name {
				b, _ := json.Marshal(map[string]any{"name": name, "size": tok.Size, "mode": 0o440, "mtime": tok.Mtime, "linkTarget": ""})
				w.Header().Set(pathStatHeader, base64.StdEncoding.EncodeToString(b))
				return
			}
		}
		w.WriteHeader(404)
	}))
	mux.HandleFunc("POST /containers/{ref}/start", withContainer(func(w http.ResponseWriter, _ *http.Request, _ string, c *fakeContainer) {
		if src := f.missingBind(c); src != "" {
			reply(w, 500, map[string]string{"message": "statfs " + src + ": no such file or directory"})
			return
		}
		c.status = "running"
		if slices.Equal(c.body.Entrypoint, []string{"rm"}) {
			c.status = "exited"
			for _, file := range c.body.Cmd {
				if vol, rel := c.volumeFile(file); f.rmExit == 0 {
					delete(f.files[vol], rel)
				}
			}
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /containers/{ref}/stop", withContainer(func(w http.ResponseWriter, r *http.Request, _ string, c *fakeContainer) {
		f.stopGrace = r.URL.Query().Get("t")
		if c.status != "running" {
			w.WriteHeader(304)
			return
		}
		c.status = "exited"
		f.logs = append(f.logs, f.stopLog...)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("DELETE /containers/{ref}", withContainer(func(w http.ResponseWriter, r *http.Request, name string, c *fakeContainer) {
		if c.status == "running" && r.URL.Query().Get("force") != "1" {
			reply(w, 409, map[string]string{"message": "container is running"})
			return
		}
		delete(f.containers, name)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET /containers/{ref}/logs", withContainer(func(w http.ResponseWriter, _ *http.Request, _ string, _ *fakeContainer) {
		_, _ = w.Write(f.logs)
	}))
	mux.HandleFunc("POST /containers/{ref}/wait", withContainer(func(w http.ResponseWriter, _ *http.Request, _ string, _ *fakeContainer) {
		reply(w, 200, map[string]int{"StatusCode": f.rmExit})
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		call := r.Method + " " + r.URL.Path
		f.calls = append(f.calls, call)
		waiting := strings.HasSuffix(call, "/wait")
		if _, c := f.find(strings.Split(r.URL.Path+"//", "/")[2]); waiting && c != nil && c.status == "exited" && c.body.Entrypoint != nil {
			waiting = false // it is over: mux answers
		}
		if (f.hang != "" && strings.HasPrefix(call, f.hang)) || (waiting && f.wait == "") {
			release := f.release
			f.mu.Unlock()
			select {
			case <-release:
			case <-r.Context().Done():
			}
			f.mu.Lock()
			return
		}
		for prefix, code := range f.fail {
			if strings.HasPrefix(call, prefix) {
				reply(w, code, map[string]string{"message": "injected failure"})
				return
			}
		}
		if waiting {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, f.wait)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// seed adds a container directly to the engine.
func (f *fakeEngine) seed(name, status string, labels map[string]string) {
	f.nextID++
	f.containers[name] = &fakeContainer{id: fmt.Sprintf("cid%d", f.nextID), status: status, body: createContainerBody{Labels: labels}}
}

func (f *fakeEngine) called(prefix string) bool {
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// fakeMinter tracks live keys per principal.
type fakeMinter struct {
	service   string
	live      map[string]int
	minted    int
	runtimes  []string
	mintErr   error
	revokeErr error
}

func newFakeMinter(service string) *fakeMinter {
	return &fakeMinter{service: service, live: map[string]int{}}
}

func (m *fakeMinter) Service() string { return m.service }
func (m *fakeMinter) Mint(_ context.Context, principal, runtime string) (string, error) {
	if m.mintErr != nil {
		return "", m.mintErr
	}
	m.minted++
	m.runtimes = append(m.runtimes, runtime)
	m.live[principal]++
	return fmt.Sprintf("secret-%s-%d", m.service, m.minted), nil
}
func (m *fakeMinter) Revoke(_ context.Context, principal string) error {
	if m.revokeErr != nil {
		return m.revokeErr
	}
	delete(m.live, principal)
	return nil
}

func newTestDriver(t *testing.T, sock string, mutate func(*Config)) *Driver {
	t.Helper()
	cfg := Config{SocketPath: sock, Image: testImage, ToolsVolume: DefaultToolsVolume, MaxWorkers: 2}
	if mutate != nil {
		mutate(&cfg)
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func testSpec() domain.WorkerSpec {
	return domain.WorkerSpec{WorkItemID: testItem, Env: map[string]string{"FLOW_WORK_ITEM_ID": testItem, "FLOW_URL": "http://flow:17200"}}
}

func TestPing(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	if err := d.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.fail["GET /_ping"] = 500
	if err := d.Ping(t.Context()); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("failing ping: %v", err)
	}
	gone := newTestDriver(t, sock+".absent", nil)
	if err := gone.Ping(t.Context()); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("absent socket: %v", err)
	}
}

func TestParseImageUser(t *testing.T) {
	for _, tc := range []struct {
		in       string
		uid, gid int
		root, ok bool
	}{
		{"1000", 1000, 0, false, true}, {"1000:1001", 1000, 1001, false, true}, {"999:999", 999, 999, false, true}, {"1000:1000", 1000, 1000, false, true},
		{"", 1000, 1000, true, true}, {"0", 1000, 1000, true, true}, {"0:0", 1000, 1000, true, true}, {"0:5", 1000, 1000, true, true},
		{"root", 1000, 1000, true, true}, {"root:root", 1000, 1000, true, true},
		{"agent", 0, 0, false, false}, {"agent:1000", 0, 0, false, false}, {"1000:staff", 1000, 0, false, false}, {"-1", 0, 0, false, false},
	} {
		user, ok := parseImageUser(tc.in)
		if want := (imageUser{uid: tc.uid, gid: tc.gid, startsAsRoot: tc.root}); user != want || ok != tc.ok {
			t.Errorf("parseImageUser(%q) = %+v, %v", tc.in, user, ok)
		}
	}
}

func TestSpawnFresh(t *testing.T) {
	f, sock := newFakeEngine(t)
	creds := filepath.Join(t.TempDir(), "creds.json")
	if err := os.WriteFile(creds, []byte("model-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newTestDriver(t, sock, func(c *Config) {
		c.Minters = []KeyMinter{newFakeMinter("flow"), newFakeMinter("hive")}
		c.ModelCredentialsFile = creds
	})
	h, err := d.SpawnWorker(t.Context(), testSpec())
	if err != nil {
		t.Fatal(err)
	}
	if want := (domain.WorkerHandle{VMName: testContainer, VMID: "cid1", Node: "local", WorkDrive: testVolume}); !reflect.DeepEqual(h, want) {
		t.Errorf("handle = %+v", h)
	}

	wantLabels := map[string]string{"dev.workfort.local": "1", "dev.workfort.wi": testItem}
	if got := f.volumes[testVolume]; fmt.Sprint(got) != fmt.Sprint(wantLabels) {
		t.Errorf("volume labels = %v", got)
	}
	c := f.containers[testContainer]
	if c.status != "running" {
		t.Errorf("status = %s", c.status)
	}
	if fmt.Sprint(c.body.Labels) != fmt.Sprint(wantLabels) || c.body.Image != testImage {
		t.Errorf("labels = %v, image = %s", c.body.Labels, c.body.Image)
	}
	if want := []string{
		"ADJUTANT_RUNTIME=adjutant-acp",
		"FLOW_TOKEN_FILE=/run/workfort/keys/flow", "FLOW_URL=http://flow:17200", "FLOW_WORK_ITEM_ID=" + testItem,
		"HIVE_TOKEN_FILE=/run/workfort/keys/hive",
	}; !slices.Equal(c.body.Env, want) {
		t.Errorf("env = %v", c.body.Env)
	}
	checkLimitedRights(t, c)
	hc := c.body.HostConfig
	if hc.NanoCpus != 2_000_000_000 || hc.Memory != 4*1024*1024*1024 || hc.NetworkMode != "workfort-local" {
		t.Errorf("host config = %+v", hc)
	}
	wantMounts := []mount{
		{Type: "volume", Source: testVolume, Target: "/workspace"},
		{Type: "volume", Source: "workfort-tools", Target: "/opt/workfort/tools", ReadOnly: true},
	}
	if !slices.Equal(hc.Mounts, wantMounts) {
		t.Errorf("mounts = %+v", hc.Mounts)
	}
	if strings.Contains(c.raw, "secret") {
		t.Errorf("secret leaked into container config: %s", c.raw)
	}

	var got []string
	tr := tar.NewReader(bytes.NewReader(c.archive))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Uid != 1000 || hdr.Gid != 1001 {
			t.Errorf("%s owned by %d:%d", hdr.Name, hdr.Uid, hdr.Gid)
		}
		data, _ := io.ReadAll(tr)
		got = append(got, fmt.Sprintf("%s %04o %s", hdr.Name, hdr.Mode, data))
	}
	want := []string{
		"run/workfort/ 0700 ", "run/workfort/keys/ 0700 ", "run/workfort/model/ 0700 ",
		"run/workfort/keys/flow 0400 secret-flow-1", "run/workfort/keys/hive 0400 secret-hive-1",
		"run/workfort/model/credentials 0400 model-secret",
	}
	if !slices.Equal(got, want) {
		t.Errorf("archive:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// checkLimitedRights checks the request as sent, so that a wrong JSON name
// cannot go unnoticed.
func checkLimitedRights(t *testing.T, c *fakeContainer) {
	t.Helper()
	var body struct {
		HostConfig map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(c.raw), &body); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"CapDrop": `["NET_RAW","NET_ADMIN"]`, "SecurityOpt": `["no-new-privileges"]`} {
		if got := string(body.HostConfig[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
}

func TestCreateContainerAlwaysLimitsRights(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	id, err := d.createContainer(t.Context(), "other", createContainerBody{
		HostConfig: hostConfig{CapDrop: []string{"CHOWN"}, SecurityOpt: []string{"seccomp=unconfined"}},
	})
	if err != nil || id != "cid1" {
		t.Fatalf("id = %q, err = %v", id, err)
	}
	checkLimitedRights(t, f.containers["other"])
}

func TestSpawnSpecOverridesDefaults(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, func(c *Config) { c.Image, c.ToolsVolume = "other", "" })
	spec := testSpec()
	spec.Image, spec.NetworkID, spec.Cores, spec.MemoryGiB = testImage, "custom", 3, 6
	if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	checkLimitedRights(t, f.containers[testContainer])
	b := f.containers[testContainer].body
	_, attached := b.NetworkingConfig.EndpointsConfig["custom"]
	if b.Image != testImage || b.HostConfig.NetworkMode != "custom" || !attached ||
		b.HostConfig.NanoCpus != 3e9 || b.HostConfig.Memory != 6<<30 || len(b.HostConfig.Mounts) != 1 {
		t.Errorf("body = %+v", b)
	}
}

func TestSpawnWithProvider(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	spec := testSpec()
	spec.HostGateway = true
	spec.Secrets = []domain.WorkerSecret{{Path: "/run/workfort/provider/api-key", Data: "sk-provider"}}
	if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	c := f.containers[testContainer]
	if want := []string{"host.docker.internal:host-gateway"}; !slices.Equal(c.body.HostConfig.ExtraHosts, want) {
		t.Errorf("extra hosts = %v", c.body.HostConfig.ExtraHosts)
	}
	if strings.Contains(c.raw, "sk-provider") {
		t.Error("the container settings reveal the secret")
	}
	found := false
	for tr := tar.NewReader(bytes.NewReader(c.archive)); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Name == "run/workfort/provider/api-key" {
			data, _ := io.ReadAll(tr)
			found = string(data) == "sk-provider" && h.Mode == 0o400 && h.Uid == 1000 && h.Gid == 1001
		}
	}
	if !found {
		t.Error("the secret was not delivered as a private file of the worker's user")
	}

	for _, p := range []string{"/etc/passwd", "/run/workfort/../x", "/run/workfort/keys/flow"} {
		spec.Secrets[0].Path = p
		if _, err := d.SpawnWorker(t.Context(), spec); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("path %s: %v", p, err)
		}
	}
}

func TestMintersLearnTheRuntime(t *testing.T) {
	for provider, want := range map[string]string{"": "acp", "work": "native"} {
		_, sock := newFakeEngine(t)
		m := newFakeMinter("hive")
		d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
		spec := testSpec()
		spec.AgentProvider = provider
		if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(m.runtimes, []string{want}) {
			t.Errorf("provider %q: runtimes = %v, want %s", provider, m.runtimes, want)
		}
	}
}

func TestSpawnReusesRunningWorker(t *testing.T) {
	f, sock := newFakeEngine(t)
	m := newFakeMinter("flow")
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
	first, err := d.SpawnWorker(t.Context(), testSpec())
	if err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	second, err := d.SpawnWorker(t.Context(), testSpec())
	if err != nil || !reflect.DeepEqual(second, first) {
		t.Errorf("second = %+v, %v", second, err)
	}
	if len(f.calls) != 1 || m.minted != 1 {
		t.Errorf("respawn made calls %v, minted %d", f.calls, m.minted)
	}
}

func TestSpawnReplacesStaleWorker(t *testing.T) {
	for _, status := range []string{"created", "exited", "dead"} {
		t.Run(status, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			f.seed(testContainer, status, nil)
			f.volumes[testVolume] = map[string]string{"stale": "1"}
			m := newFakeMinter("flow")
			m.live["local-worker-wi-be027755"] = 1
			d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
			h, err := d.SpawnWorker(t.Context(), testSpec())
			if err != nil {
				t.Fatal(err)
			}
			if h.VMID != "cid2" || f.volumes[testVolume]["stale"] != "" {
				t.Errorf("stale worker reused: %+v, volume %v", h, f.volumes[testVolume])
			}
			if m.live["local-worker-wi-be027755"] != 1 {
				t.Errorf("live keys = %v, want only the new one", m.live)
			}
		})
	}
}

func TestSpawnRollsBack(t *testing.T) {
	for _, failing := range []string{"GET /images/", "POST /volumes/create", "POST /containers/create", "PUT /containers/cid1/archive", "POST /containers/cid1/start", "mint"} {
		t.Run(failing, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			flow, hive := newFakeMinter("flow"), newFakeMinter("hive")
			wantErr := domain.ErrRuntimeUnavailable
			if failing == "mint" {
				hive.mintErr = errors.New("mint refused")
				wantErr = hive.mintErr
			} else {
				f.fail[failing] = 500
			}
			d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{flow, hive} })
			if _, err := d.SpawnWorker(t.Context(), testSpec()); !errors.Is(err, wantErr) {
				t.Fatalf("err = %v", err)
			}
			if len(f.containers) != 0 || len(f.volumes) != 0 || len(flow.live) != 0 || len(hive.live) != 0 {
				t.Errorf("left behind: containers %v, volumes %v, keys %v %v", f.containers, f.volumes, flow.live, hive.live)
			}
		})
	}
}

func TestSpawnCapacity(t *testing.T) {
	f, sock := newFakeEngine(t)
	// Local WorkFort services share the dev.workfort.local label but are not workers.
	for _, svc := range []string{"pylon", "flow", "hive"} {
		f.seed(svc, "running", map[string]string{labelLocal: "1"})
	}
	f.seed("stopped", "exited", map[string]string{labelLocal: "1", labelWorkItem: "wi_0"})
	f.seed("one", "running", map[string]string{labelLocal: "1", labelWorkItem: "wi_1"})
	d := newTestDriver(t, sock, nil)
	if _, err := d.SpawnWorker(t.Context(), testSpec()); err != nil {
		t.Fatalf("below the limit: %v", err)
	}
	spec := testSpec()
	spec.WorkItemID = "wi_3"
	_, err := d.SpawnWorker(t.Context(), spec)
	var full *domain.WorkerCapacityError
	if !errors.As(err, &full) || !slices.Equal(full.Nodes, []string{nodeName}) || !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("at the limit: %v", err)
	}
	if f.containers["workfort-adjutant-wi_3"] != nil || f.volumes["workfort-ws-wi_3"] != nil {
		t.Error("refused spawn created resources")
	}
	// The queued start succeeds once a slot is free.
	if err := d.TeardownWorker(t.Context(), testSpec().WorkItemID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
		t.Fatalf("after a slot was freed: %v", err)
	}
}

func TestConcurrentSpawnsRespectCapacity(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			spec := testSpec()
			spec.WorkItemID = fmt.Sprintf("wi_%d", i)
			_, _ = d.SpawnWorker(context.Background(), spec)
		})
	}
	wg.Wait()
	if len(f.containers) != 2 {
		t.Errorf("%d workers running, want 2", len(f.containers))
	}
}

func TestSpawnValidation(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, func(c *Config) { c.Image = "" })
	for name, mutate := range map[string]func(*domain.WorkerSpec){
		"empty id": func(s *domain.WorkerSpec) { s.WorkItemID = "" },
		"path id":  func(s *domain.WorkerSpec) { s.WorkItemID = "../x" },
		"no image": func(*domain.WorkerSpec) {},
		"sizing":   func(s *domain.WorkerSpec) { s.Image, s.Cores = testImage, -1 },
	} {
		spec := testSpec()
		mutate(&spec)
		if _, err := d.SpawnWorker(t.Context(), spec); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("engine called: %v", f.calls)
	}
}

func TestNewValidation(t *testing.T) {
	for name, cfg := range map[string]Config{
		"no workers":       {},
		"negative cores":   {MaxWorkers: 1, Cores: -1},
		"relative tools":   {MaxWorkers: 1, ToolsMount: "tools"},
		"creds outside":    {MaxWorkers: 1, ModelCredentialsPath: "/home/agent/.creds"},
		"creds escape":     {MaxWorkers: 1, ModelCredentialsPath: "/run/workfort/../x"},
		"creds over keys":  {MaxWorkers: 1, ModelCredentialsPath: "/run/workfort/keys/flow"},
		"duplicate minter": {MaxWorkers: 1, Minters: []KeyMinter{newFakeMinter("a"), newFakeMinter("a")}},
		"minter path":      {MaxWorkers: 1, Minters: []KeyMinter{newFakeMinter("../a")}},
	} {
		if _, err := New(cfg); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTeardown(t *testing.T) {
	f, sock := newFakeEngine(t)
	m := newFakeMinter("flow")
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
	if _, err := d.SpawnWorker(t.Context(), testSpec()); err != nil {
		t.Fatal(err)
	}
	// The node pin of a Nexus-style instance config must not get in the way.
	if err := d.TeardownWorker(t.Context(), testItem, "http://elsewhere:8377"); err != nil {
		t.Fatal(err)
	}
	if len(f.containers) != 0 || len(f.volumes) != 0 || len(m.live) != 0 {
		t.Errorf("left behind: %v %v %v", f.containers, f.volumes, m.live)
	}
	if !f.called("POST /containers/" + testContainer + "/stop") {
		t.Error("worker was not stopped gracefully")
	}
	if err := d.TeardownWorker(t.Context(), testItem, ""); err != nil {
		t.Errorf("repeated teardown: %v", err)
	}
}

func TestKeepWorkspace(t *testing.T) {
	f, sock := newFakeEngine(t)
	m := newFakeMinter("flow")
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
	if _, err := d.SpawnWorker(t.Context(), testSpec()); err != nil {
		t.Fatal(err)
	}
	f.containers[testContainer].status = "exited"
	f.calls = nil
	for range 2 {
		if err := d.ReleaseWorker(t.Context(), testItem, ""); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.containers) != 0 || len(m.live) != 0 || len(f.volumes) != 1 {
		t.Fatalf("after release: containers %v, keys %v, volumes %v; want only the workspace", f.containers, m.live, f.volumes)
	}

	spec := testSpec()
	spec.KeepWorkspace = true
	f.fail["POST /containers/cid2/start"] = 500
	if _, err := d.SpawnWorker(t.Context(), spec); err == nil {
		t.Fatal("started")
	}
	if len(f.containers) != 0 || len(f.volumes) != 1 {
		t.Fatalf("after a failed start: containers %v, volumes %v", f.containers, f.volumes)
	}
	clear(f.fail)
	f.seed(testContainer, "exited", map[string]string{labelWorkItem: testItem}) // never released
	if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if c := f.containers[testContainer]; c == nil || c.status != "running" || c.body.HostConfig.Mounts[0].Source != testVolume {
		t.Errorf("container = %+v", c)
	}
	if f.called("DELETE /volumes/") {
		t.Error("the workspace was removed")
	}
}

func TestTeardownErrors(t *testing.T) {
	setup := func(t *testing.T) (*fakeEngine, *fakeMinter, *Driver) {
		f, sock := newFakeEngine(t)
		m := newFakeMinter("flow")
		d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
		if _, err := d.SpawnWorker(t.Context(), testSpec()); err != nil {
			t.Fatal(err)
		}
		return f, m, d
	}
	t.Run("stop failure is tolerated", func(t *testing.T) {
		f, _, d := setup(t)
		f.fail["POST /containers/"] = 500
		if err := d.TeardownWorker(t.Context(), testItem, ""); err != nil || len(f.containers) != 0 {
			t.Errorf("err = %v, containers = %v", err, f.containers)
		}
	})
	for _, failing := range []string{"DELETE /containers/", "DELETE /volumes/"} {
		t.Run(failing, func(t *testing.T) {
			f, m, d := setup(t)
			f.fail[failing] = 500
			if err := d.TeardownWorker(t.Context(), testItem, ""); !errors.Is(err, domain.ErrRuntimeUnavailable) {
				t.Errorf("err = %v", err)
			}
			if len(m.live) != 0 {
				t.Error("keys not revoked after a failed removal")
			}
			delete(f.fail, failing)
			if err := d.TeardownWorker(t.Context(), testItem, ""); err != nil {
				t.Errorf("retry: %v", err)
			}
		})
	}
	t.Run("revoke", func(t *testing.T) {
		f, m, d := setup(t)
		m.revokeErr = errors.New("service down")
		if err := d.TeardownWorker(t.Context(), testItem, ""); !errors.Is(err, m.revokeErr) {
			t.Errorf("err = %v", err)
		}
		if len(f.containers) != 0 {
			t.Error("container kept")
		}
	})
}

// logFrame is a chunk of output as the engine sends it.
func logFrame(stream byte, chunk string) []byte {
	header := make([]byte, 8, 8+len(chunk))
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(chunk)))
	return append(header, chunk...)
}

func TestStopKeepsLogUntilTeardown(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	if err := d.StopWorker(t.Context(), testItem, "", domain.WorkerStopGrace); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no worker: %v", err)
	}
	if err := d.StopWorker(t.Context(), "../x", "", domain.WorkerStopGrace); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("invalid item: %v", err)
	}
	if _, err := d.SpawnWorker(t.Context(), testSpec()); err != nil {
		t.Fatal(err)
	}
	f.logs, f.stopLog = logFrame(1, "working\n"), logFrame(1, "summary\n")

	f.fail["POST /containers/"+testContainer+"/stop"] = 500
	if err := d.StopWorker(t.Context(), testItem, "", domain.WorkerStopGrace); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("failed stop: %v", err)
	}
	clear(f.fail)
	for range 2 { // the second time it has stopped already
		if err := d.StopWorker(t.Context(), testItem, "", domain.WorkerStopGrace); err != nil {
			t.Fatal(err)
		}
	}
	if c := f.containers[testContainer]; c == nil || c.status != "exited" || len(f.volumes) != 1 || f.stopGrace != "10" {
		t.Fatalf("container = %+v, volumes = %v, grace = %q", c, f.volumes, f.stopGrace)
	}
	if err := d.StopWorker(t.Context(), testItem, "", 90*time.Second); err != nil || f.stopGrace != "90" {
		t.Errorf("long grace = %q, %v", f.stopGrace, err)
	}
	rc, err := d.WorkerLogs(t.Context(), testItem, "", domain.WorkerLogsOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if b, err := io.ReadAll(rc); err != nil || string(b) != "working\nsummary\n" {
		t.Errorf("logs = %q, %v", b, err)
	}
	if err := d.TeardownWorker(t.Context(), testItem, ""); err != nil || len(f.containers) != 0 {
		t.Errorf("teardown: %v, containers = %v", err, f.containers)
	}
}

func TestInspectAndLogs(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	if _, err := d.InspectWorker(t.Context(), testItem, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing worker: %v", err)
	}
	if _, err := d.WorkerLogs(t.Context(), testItem, "", domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing worker logs: %v", err)
	}

	f.seed(testContainer, "running", nil)
	st, err := d.InspectWorker(t.Context(), testItem, "")
	if err != nil || st.State != domain.WorkerStateRunning || st.LastExitCode != nil || st.StoppedAt != nil {
		t.Errorf("running: %+v, %v", st, err)
	}
	if st.StartedAt == nil || !st.StartedAt.Equal(time.Date(2026, 12, 15, 1, 2, 3, 5e8, time.UTC)) {
		t.Errorf("started at %v", st.StartedAt)
	}
	f.containers[testContainer].status = "exited"
	st, err = d.InspectWorker(t.Context(), testItem, "")
	if err != nil || !domain.WorkerStateDead(st.State) || st.LastExitCode == nil || *st.LastExitCode != 3 {
		t.Errorf("exited: %+v, %v", st, err)
	}

	for i, chunk := range []string{"out line\n", "", "err line\n"} {
		f.logs = append(f.logs, logFrame(byte(1+i%2), chunk)...)
	}
	rc, err := d.WorkerLogs(t.Context(), testItem, "", domain.WorkerLogsOpts{Tail: 5})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if b, err := io.ReadAll(rc); err != nil || string(b) != "out line\nerr line\n" {
		t.Errorf("logs = %q, %v", b, err)
	}
}
