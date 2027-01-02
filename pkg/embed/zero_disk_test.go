// SPDX-License-Identifier: Apache-2.0
package embed_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/media/s3test"
	"github.com/Work-Fort/Flow/pkg/embed"
)

// Files of these sizes don't fit into the memory that Flow has for one: the first goes
// to the bucket in parts, the second through it.
const (
	bigFile  = 9 << 20
	cardFile = 2 << 20
)

// noDisk makes every directory that Flow could write to unusable, also for root, and
// returns one below it. At the end it checks that nothing was made there.
func noDisk(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	// Root may write to a read-only directory, but nobody below a file.
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil { //nolint:gosec // a directory
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if got, err := os.ReadDir(root); err != nil || len(got) != 1 {
			t.Errorf("files on the disk: %v, %v", got, err)
		}
		_ = os.Chmod(root, 0o700) //nolint:gosec // as above
	})
	dir := filepath.Join(file, "dir")
	for _, name := range []string{"TMPDIR", "HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(name, dir)
	}
	if f, err := os.CreateTemp("", "x"); err == nil {
		t.Fatalf("%s can be written", f.Name())
	}
	return dir
}

// TestCloudModeZeroHostDisk runs everything in which Flow handles files, with no disk to
// write to. It changes the environment, so it can't be parallel.
func TestCloudModeZeroHostDisk(t *testing.T) {
	for _, c := range []struct {
		name              string
		postgres, dataDir bool
		media             string // direct, proxied or database
	}{
		{"Postgres/DirectBucket", true, false, "direct"},
		{"Postgres/DirectBucketWithDataDir", true, true, "direct"},
		{"Postgres/Bucket", true, false, "proxied"},
		{"Postgres/Database", true, false, "database"},
		{"SQLite/DirectBucket", false, false, "direct"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dsn := ""
			if c.postgres {
				dsn = newDatabase(t)
			} else {
				dsn = filepath.Join(t.TempDir(), "flow.db")
			}
			dir := noDisk(t)
			people, chat, nexus := newSignIn(t), newDiskChat(t), newDiskNexus(t)
			f := &uploadFlow{dsn: dsn, bucket: s3test.New(t), prefix: "fort-cloud", quota: newQuota(1 << 30)}
			cfg := embed.Config{
				FortID: f.prefix, DatabaseDSN: dsn, RequireAuth: true, RequirePolicy: true,
				PolicyContent: strings.Replace(uploadPolicy(), `["admin"]`, `["admin", "kim"]`, 1),
				OIDCIssuer:    people.url, OIDCAudience: "flow", SharkfinURL: chat.url, ServiceToken: "svc",
				Nexus:              &embed.Nexus{Token: "nxk_test", JobsURL: nexus.url},
				MediaSigningSecret: strings.Repeat("s", 32), MediaQuota: f.quota, MediaSweepInterval: 50 * time.Millisecond,
			}
			if c.dataDir {
				cfg.DataDir = dir
			}
			if c.media == "database" {
				cfg.MediaInDatabase = true
			} else {
				cfg.MediaS3 = &embed.MediaS3Config{Endpoint: f.bucket.URL, Bucket: s3test.Name, Region: s3test.Region,
					AccessKey: s3test.AccessKey, SecretKey: s3test.SecretKey, Direct: c.media == "direct"}
			}
			m, err := embed.Start(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := m.Close(ctx); err != nil {
					t.Errorf("close: %v", err)
				}
			})
			f.front(t, m.Handler())
			f.fill(t)
			kim := people.token(t, "kim")

			diskBots(t, f)
			if c.media == "direct" {
				diskDirectUpload(t, f)
			}
			diskChatCopy(t, f, chat, kim)
			diskJob(t, f, chat, nexus, kim)
			f.empty(t)
			if n := f.bucket.Unfinished(); n != 0 {
				t.Errorf("%d unfinished uploads", n)
			}
			if c.media == "database" {
				var n int
				if err := f.db.QueryRow(`SELECT COUNT(*) FROM media_objects`).Scan(&n); err != nil || n != 0 {
					t.Errorf("%d files left in the database, %v", n, err)
				}
			}
		})
	}
}

// diskBots creates a bot, rotates its key and deletes it.
func diskBots(t *testing.T, f *uploadFlow) {
	t.Helper()
	project := f.create(t, "/v1/projects", map[string]any{"name": "bots", "channel_name": "bots", "channel_already_exists": true})
	path := "/v1/projects/" + project + "/bot"
	hash := func() (h string) {
		t.Helper()
		if err := f.db.QueryRow(`SELECT api_key_hash FROM bots WHERE project_id = '` + project + `'`).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	var keys []string
	for _, c := range []struct {
		path   string
		status int
	}{{path, http.StatusCreated}, {path + "/rotate-key", http.StatusOK}} {
		status, raw := f.call(t, http.MethodPost, c.path, f.admin, map[string]any{})
		var out struct {
			Key string `json:"plaintext_api_key"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil || status != c.status || out.Key == "" {
			t.Fatalf("POST %s = %d %s", c.path, status, raw)
		}
		if sum := sha256.Sum256([]byte(out.Key)); hash() != hex.EncodeToString(sum[:]) {
			t.Errorf("POST %s: the stored hash isn't that of the key", c.path)
		}
		keys = append(keys, out.Key)
	}
	if keys[0] == keys[1] {
		t.Error("the key did not change")
	}
	if status, raw := f.call(t, http.MethodDelete, path, f.admin, nil); status != http.StatusNoContent {
		t.Errorf("delete = %d %s", status, raw)
	}
	if status, _ := f.call(t, http.MethodGet, path, f.admin, nil); status != http.StatusNotFound {
		t.Errorf("the deleted bot = %d", status)
	}
}

func diskDirectUpload(t *testing.T, f *uploadFlow) {
	t.Helper()
	data := pngHead + rand.Text()
	_, a := f.upload(t, f.item, "a.png", "image/png", data)
	if _, got := f.download(t, a.GetUrl()); got != data {
		t.Errorf("download = %q", got)
	}
	f.remove(t, f.item, a.GetId())
	f.empty(t)
}

// attached is an attachment as Flow lists it.
type attached struct {
	ID, Filename, Source, URL string
	SizeBytes                 int64 `json:"size_bytes,string"`
}

// wantFiles checks that item has exactly files, by name, and deletes them.
func (f *uploadFlow) wantFiles(t *testing.T, item string, files map[string]string) {
	t.Helper()
	status, raw := f.call(t, http.MethodGet, "/v1/items/"+item+"/attachments", f.admin, nil)
	var list struct{ Attachments []attached }
	if err := json.Unmarshal([]byte(raw), &list); err != nil || status != http.StatusOK {
		t.Fatalf("attachments = %d, %v: %s", status, err, raw)
	}
	got := map[string]string{}
	for _, a := range list.Attachments {
		status, h, body := request(t, http.MethodGet, f.base+a.URL, nil, "")
		if status == http.StatusFound {
			status, _, body = request(t, http.MethodGet, h.Get("Location"), nil, "")
		}
		if status != http.StatusOK || int64(len(body)) != a.SizeBytes {
			t.Errorf("%s = %d, %d bytes", a.Filename, status, len(body))
		}
		got[a.Filename] = body
		f.remove(t, item, a.ID)
	}
	sameFiles(t, "attachments", got, files)
}

func sameFiles(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("%s: %v, want %v, or their bytes differ", what, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}

// diskChatCopy copies files from the chat, which doesn't say how large they are.
func diskChatCopy(t *testing.T, f *uploadFlow, chat *diskChat, kim string) {
	t.Helper()
	files := map[string]string{"small.txt": "some text", "big.txt": strings.Repeat("chat file\n", bigFile/10)}
	for name, data := range files {
		id := chat.add(name, data)
		if status, raw := f.call(t, http.MethodPost, "/v1/items/"+f.item+"/attachments", kim, map[string]any{"sharkfin_attachment_id": id}); status != http.StatusCreated {
			t.Fatalf("copy %s = %d %s", name, status, raw)
		}
	}
	f.wantFiles(t, f.item, files)
	f.empty(t)
}

// diskJob runs a Nexus job whose files go to the item and the chat, and then posts a
// card with files from the chat at the gate behind it.
func diskJob(t *testing.T, f *uploadFlow, chat *diskChat, nexus *diskNexus, kim string) {
	t.Helper()
	template := f.create(t, "/v1/templates", map[string]any{"name": "Job"})
	id := func(s string) string { return s + "_" + template }
	status, raw := f.call(t, http.MethodPatch, "/v1/templates/"+template, f.admin, map[string]any{
		"steps": []map[string]any{
			{"id": id("dev"), "key": "dev", "name": "Dev", "type": "task", "position": 0},
			{"id": id("build"), "key": "build", "name": "Build", "type": "task", "position": 1},
			{"id": id("review"), "key": "review", "name": "Review", "type": "gate", "position": 2,
				"approval": map[string]any{"mode": "any", "approver_role_id": "", "required_approvers": 1, "rejection_step_id": id("dev")}},
			{"id": id("done"), "key": "done", "name": "Done", "type": "task", "position": 3},
		},
		"transitions": []map[string]any{
			{"id": id("start"), "key": "start", "name": "Start", "from_step_id": id("dev"), "to_step_id": id("build")},
			{"id": id("built"), "key": "built", "name": "Built", "from_step_id": id("build"), "to_step_id": id("review")},
			{"id": id("finish"), "key": "finish", "name": "Finish", "from_step_id": id("review"), "to_step_id": id("done")},
		},
		"integration_hooks": []map[string]any{{
			"id": id("hook"), "transition_id": id("start"), "event": "transition", "adapter_type": "nexus", "action": "submit_job",
			"config": map[string]any{"job": map[string]any{"build": map[string]any{"profile": "go"}}, "on_success": "built",
				"artifacts": map[string]any{"include_defaults": true, "attach_to_work_item": true}},
		}},
	})
	if status != http.StatusOK {
		t.Fatalf("patch the template = %d %s", status, raw)
	}
	instance := f.create(t, "/v1/instances", map[string]any{"template_id": template, "team_id": "team", "name": "Jobs",
		"integration_configs": []map[string]any{{"adapter_type": "nexus", "config": map[string]any{"owner": "flow"}}}})
	item := f.create(t, "/v1/instances/"+instance+"/items", map[string]any{"title": "Job", "fields": map[string]any{"notify_channel": "builds"}})
	if status, raw := f.call(t, http.MethodPost, "/v1/items/"+item+"/transition", f.admin, map[string]any{"transition_id": id("start")}); status != http.StatusOK {
		t.Fatalf("start = %d %s", status, raw)
	}

	taken := map[string]string{"report.txt": "12 tests passed\n", "log.txt": strings.Repeat("a line of a log\n", bigFile/16)}
	files := maps.Clone(taken)
	files["tool"] = "\x7fELF" + strings.Repeat("\x00", 1000) // not of a type that is taken
	files["forged.txt"] = "not what was announced"
	files["forged-log.txt"] = strings.Repeat("forged\n", bigFile/7)
	nexus.finish("flow-"+item+"-1", files)
	chat.uploaded() // forget earlier ones
	if status, raw := f.call(t, http.MethodPost, "/v1/items/"+item+"/sync", f.admin, nil); status != http.StatusOK || !strings.Contains(raw, `"transitioned":true`) {
		t.Fatalf("sync = %d %s", status, raw)
	}
	sameFiles(t, "files of the job in the chat", chat.uploaded(), taken)
	f.wantFiles(t, item, taken)
	f.empty(t)

	shown := map[string]string{"shot.png": pngHead, "cut.mp4": strings.Repeat("video", cardFile/5)}
	var ids []string
	for name, data := range shown {
		ids = append(ids, chat.add(name, data))
	}
	if status, raw := f.call(t, http.MethodPost, "/v1/items/"+item+"/gate-card", kim, map[string]any{"channel": "builds", "attachment_ids": ids}); status != http.StatusCreated {
		t.Fatalf("gate card = %d %s", status, raw)
	}
	sameFiles(t, "files of the card", chat.uploaded(), shown)
}

// diskChat is a Sharkfin that never says how large a file is, but demands to be told.
type diskChat struct {
	url   string
	mu    sync.Mutex
	files map[string][2]string // id -> name and bytes
	ups   map[string]string    // name -> bytes
}

func newDiskChat(t *testing.T) *diskChat {
	c := &diskChat{files: map[string][2]string{}, ups: map[string]string{}}
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /api/v1/media/config", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"enabled": true, "max_upload_bytes": 1 << 30, "max_attachments": 10})
	})
	mux.HandleFunc("POST /api/v1/attachments/{id}/check-access", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"allowed": true})
	})
	mux.HandleFunc("POST /api/v1/attachments/urls", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ IDs []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		urls := map[string]any{}
		for _, id := range in.IDs {
			urls[id] = map[string]any{"url": "/media/" + id}
		}
		answer(w, http.StatusOK, map[string]any{"urls": urls})
	})
	mux.HandleFunc("GET /media/{id}", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		file := c.files[r.PathValue("id")]
		c.mu.Unlock()
		w.Header().Set("Content-Disposition", "attachment; filename="+file[0])
		w.Header().Set("Content-Type", "application/octet-stream")
		w.(http.Flusher).Flush() // without a Content-Length
		_, _ = io.WriteString(w, file[1])
	})
	mux.HandleFunc("POST /api/v1/channels/{channel}/attachments", func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength < 0 {
			answer(w, http.StatusLengthRequired, map[string]any{"error": "no length"})
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return // given up
		}
		name := r.URL.Query().Get("filename")
		c.mu.Lock()
		defer c.mu.Unlock()
		c.ups[name] = string(b)
		answer(w, http.StatusCreated, map[string]any{"attachment": map[string]any{"id": "att_up_" + strconv.Itoa(len(c.ups))}})
	})
	for _, path := range []string{"messages", "ask"} {
		mux.HandleFunc("POST /api/v1/channels/{channel}/"+path, func(w http.ResponseWriter, _ *http.Request) {
			answer(w, http.StatusCreated, map[string]any{"id": 7, "seq": 7})
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

func (c *diskChat) add(name, data string) (id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id = fmt.Sprintf("att_%d", len(c.files)+1)
	c.files[id] = [2]string{name, data}
	return id
}

// uploaded returns what Flow uploaded since the last call.
func (c *diskChat) uploaded() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.ups
	c.ups = map[string]string{}
	return out
}

// diskNexus is a Nexus with jobs that end when the test says so.
type diskNexus struct {
	url   string
	mu    sync.Mutex
	done  map[string]bool
	files map[string]string
}

func newDiskNexus(t *testing.T) *diskNexus {
	n := &diskNexus{done: map[string]bool{}}
	mux := http.NewServeMux()
	job := func(w http.ResponseWriter, status int, id string) {
		n.mu.Lock()
		defer n.mu.Unlock()
		out := map[string]any{"id": id, "state": "pending", "attempt": 1, "spec": map[string]any{"build": map[string]any{"profile": "go"}}, "run": map[string]any{}}
		if n.done[id] {
			var list []map[string]any
			for name, data := range n.files {
				if strings.HasPrefix(name, "forged") {
					data = strings.ToUpper(data) // the announced one
				}
				sum := sha256.Sum256([]byte(data))
				list = append(list, map[string]any{"name": name, "bytes": len(data), "sha256": hex.EncodeToString(sum[:])})
			}
			out["state"], out["run"] = "done", map[string]any{"build": map[string]any{"collected": true, "artifacts": list}}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(out)
	}
	mux.HandleFunc("POST /v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ ID string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		job(w, http.StatusCreated, in.ID)
	})
	mux.HandleFunc("GET /v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) { job(w, http.StatusOK, r.PathValue("id")) })
	mux.HandleFunc("GET /v1/jobs/{id}/artifacts/content", func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		data := n.files[r.URL.Query().Get("name")]
		n.mu.Unlock()
		_, _ = io.WriteString(w, data)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	n.url = srv.URL
	return n
}

func (n *diskNexus) finish(job string, files map[string]string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.done[job], n.files = true, files
}

// diskCalls are the functions of package os that make or change files.
var diskCalls = []string{"Chmod", "CopyFS", "Create", "CreateTemp", "Link", "Mkdir", "MkdirAll", "MkdirTemp", "OpenFile", "OpenRoot", "Rename", "Symlink", "Truncate", "WriteFile"}

// formCalls are methods of http.Request that keep large uploads in temporary files.
var formCalls = []string{"FormFile", "FormValue", "ParseMultipartForm", "PostFormValue"}

// diskUses are the places that may use the disk, and when they do. None is reached
// with the files in a bucket or the database, unless the configuration names a path.
var diskUses = map[string]string{
	"internal/audit/file_target.go":      "AuditSinkFile",
	"internal/auth/oidc.go":              "OIDCConfig.CacheFile, which pkg/embed never sets",
	"internal/daemon/bot_keys.go":        "BotKeysDir",
	"internal/infra/sqlite/localseed.go": "a SQLite database, which is a file",
	"internal/media/signer.go":           "no MediaSigningSecret, which needs a MediaDir",
	"internal/media/store.go":            "MediaDir",
}

// TestNoNewDiskWrites checks that nothing else in an embedded Flow makes files.
func TestNoNewDiskWrites(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", "-f",
		`{{if .Module}}{{if .Module.Main}}{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{end}}{{end}}`, ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files := strings.Fields(string(out))
	used := map[string]bool{}
	seen := map[string]bool{}
	for _, path := range files {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		seen[filepath.ToSlash(filepath.Dir(rel))] = true
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		osName := ""
		for _, imp := range parsed.Imports {
			switch imp.Path.Value {
			case `"os"`:
				if osName = "os"; imp.Name != nil {
					osName = imp.Name.Name
				}
			case `"io/ioutil"`:
				t.Errorf("%s imports io/ioutil", rel)
			}
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, _ := sel.X.(*ast.Ident)
			if !slices.Contains(formCalls, sel.Sel.Name) && (osName == "" || x == nil || x.Name != osName || !slices.Contains(diskCalls, sel.Sel.Name)) {
				return true
			}
			if used[filepath.ToSlash(rel)] = true; diskUses[filepath.ToSlash(rel)] == "" {
				t.Errorf("%s: %s may write to the local disk, which a Flow in the cloud must not", fset.Position(sel.Pos()), sel.Sel.Name)
			}
			return true
		})
	}
	for _, dir := range []string{"internal/workflow", "internal/daemon", "pkg/embed"} {
		if !seen[dir] {
			t.Errorf("%s was not checked", dir)
		}
	}
	for path := range diskUses {
		if !used[path] {
			t.Errorf("%s no longer uses the disk: remove it from diskUses", path)
		}
	}
}
