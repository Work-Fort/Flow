// SPDX-License-Identifier: Apache-2.0
package embed_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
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
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/media/s3test"
	"github.com/Work-Fort/Flow/pkg/client"
	"github.com/Work-Fort/Flow/pkg/embed"
)

const pngHead = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"

// quota is what a Fort's services would share.
type quota struct {
	mu                  sync.Mutex
	limit               int64
	reserved, committed map[string]int64
}

func newQuota(limit int64) *quota {
	return &quota{limit: limit, reserved: map[string]int64{}, committed: map[string]int64{}}
}

func (q *quota) Reserve(_ context.Context, id string, n int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.reserved[id]; ok {
		return nil
	}
	r, c := q.sums()
	if r+c+n > q.limit {
		return fmt.Errorf("%w: test", embed.ErrMediaQuotaExceeded)
	}
	q.reserved[id] = n
	return nil
}

func (q *quota) Commit(_ context.Context, id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if n, ok := q.reserved[id]; ok {
		delete(q.reserved, id)
		q.committed[id] = n
	}
	return nil
}

func (q *quota) Release(_ context.Context, id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.reserved, id)
	delete(q.committed, id)
	return nil
}

func (q *quota) sums() (reserved, committed int64) {
	for _, n := range q.reserved {
		reserved += n
	}
	for _, n := range q.committed {
		committed += n
	}
	return
}

func (q *quota) used() (reserved, committed int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.sums()
}

// uploadFlow is a running Flow, embedded or a daemon, whose files are in bucket.
type uploadFlow struct {
	base, dsn, prefix string
	bucket            *s3test.Bucket
	// quota is nil for a daemon, which has none.
	quota *quota
	// disk is everything that Flow may write to, but its database.
	disk string
	// admin may do everything; reader only reads; writer and worker attach files.
	admin, reader, writer, worker string
	instance, item                string
	// received and sent are the bytes of the bodies that went through Flow.
	received, sent atomic.Int64
	db             *sql.DB
}

func uploadPolicy() string {
	return `{"flow": [
		{"project": "*", "principals": ["admin"], "capabilities": ["*"]},
		{"project": "*", "principals": ["reader"], "capabilities": ["work_item:read"]},
		{"project": "*", "principals": ["writer", "worker"], "capabilities": ["work_item:read", "work_item:create"]},
	]}`
}

// front counts what passes through a Flow.
func (f *uploadFlow) front(t *testing.T, h http.Handler) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = countBody{r.Body, &f.received}
		h.ServeHTTP(countWriter{w, &f.sent}, r)
	}))
	t.Cleanup(srv.Close)
	f.base = srv.URL
}

type countBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c countBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

type countWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c countWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}
func (c countWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

const uploadQuota = 1 << 20

func startEmbedded(t *testing.T, dsn string, bucket *s3test.Bucket) *uploadFlow {
	t.Helper()
	f := &uploadFlow{dsn: dsn, bucket: bucket, prefix: "fort-embedded", quota: newQuota(uploadQuota), disk: t.TempDir()}
	m, err := embed.Start(t.Context(), embed.Config{
		FortID: f.prefix, DatabaseDSN: dsn, RequireAuth: true, RequirePolicy: true, PolicyContent: uploadPolicy(),
		DataDir: f.disk, MediaSigningSecret: strings.Repeat("s", 32), MediaQuota: f.quota, MediaMaxUploadBytes: 2 * uploadQuota,
		MediaSweepInterval: 50 * time.Millisecond, MediaUploadsPerMinute: 40,
		MediaS3: &embed.MediaS3Config{Endpoint: bucket.URL, Bucket: s3test.Name, Region: s3test.Region,
			AccessKey: s3test.AccessKey, SecretKey: s3test.SecretKey, Direct: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	f.front(t, m.Handler())
	f.fill(t)
	return f
}

var flowBinary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "flow-direct-*")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "flow")
	out, err := exec.Command("go", "build", "-o", bin, "github.com/Work-Fort/Flow").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return bin, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if flowBinaryUsed.Load() {
		if bin, err := flowBinary(); err == nil {
			_ = os.RemoveAll(filepath.Dir(bin))
		}
	}
	os.Exit(code)
}

var flowBinaryUsed atomic.Bool

func binary(t *testing.T) string {
	t.Helper()
	flowBinaryUsed.Store(true)
	bin, err := flowBinary()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

// plainEnv is the environment without what configures Flow.
func plainEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "FLOW_") })
}

func startConnected(t *testing.T, dsn string, bucket *s3test.Bucket) *uploadFlow {
	t.Helper()
	f := &uploadFlow{dsn: dsn, bucket: bucket, prefix: "fort-connected", disk: t.TempDir()}
	bin := binary(t)
	policy := filepath.Join(t.TempDir(), "policy.hujson")
	if err := os.WriteFile(policy, []byte(uploadPolicy()), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	_ = l.Close()
	var logs bytes.Buffer
	cmd := exec.Command(bin, "daemon", "--bind", "127.0.0.1", "--port", port, "--db", dsn, "--policy-file", policy, "--require-policy",
		"--media-s3-endpoint", bucket.URL, "--media-s3-bucket", s3test.Name, "--media-s3-prefix", f.prefix, "--media-s3-region", s3test.Region,
		"--media-s3-direct", "--media-sweep-interval", "50ms", "--media-uploads-per-minute", "40", "--media-max-upload-bytes", fmt.Sprint(2*uploadQuota))
	cmd.Env = append(plainEnv(), "FLOW_MEDIA_S3_ACCESS_KEY="+s3test.AccessKey, "FLOW_MEDIA_S3_SECRET_KEY="+s3test.SecretKey,
		"FLOW_MEDIA_SIGNING_SECRET="+strings.Repeat("s", 32),
		// Spooling a file would fail.
		"TMPDIR="+f.disk+"/nowhere", "HOME="+f.disk,
		"XDG_CONFIG_HOME="+f.disk+"/config", "XDG_STATE_HOME="+f.disk+"/state")
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("daemon: %s", logs.Bytes()[max(0, logs.Len()-4000):])
		}
	})
	eventually(t, "the daemon is ready", func() bool {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	to, _ := url.Parse("http://" + addr)
	f.front(t, httputil.NewSingleHostReverseProxy(to))
	f.fill(t)
	return f
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(25 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not in time: %s", what)
		}
	}
}

func (f *uploadFlow) fill(t *testing.T) {
	t.Helper()
	keys := &fort{dsn: f.dsn}
	f.admin, f.reader, f.writer, f.worker = keys.key(t, "admin"), keys.key(t, "reader"), keys.key(t, "writer"), keys.key(t, "worker")
	driver, dsn := "pgx", f.dsn
	if !strings.HasPrefix(dsn, "postgres") {
		driver, dsn = "sqlite", dsn+"?_pragma=busy_timeout(10000)"
	}
	var err error
	if f.db, err = sql.Open(driver, dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	project := f.create(t, "/v1/projects", map[string]any{"name": "files", "channel_name": "general", "channel_already_exists": true})
	f.instance = f.create(t, "/v1/instances", map[string]any{"template_id": "dual-forge-sdlc", "team_id": "team", "project_id": project, "name": "files"})
	f.item = f.newItem(t)
}

func (f *uploadFlow) create(t *testing.T, path string, body any) string {
	t.Helper()
	status, raw := f.call(t, http.MethodPost, path, f.admin, body)
	var out struct{ ID string }
	if err := json.Unmarshal([]byte(raw), &out); err != nil || status != http.StatusCreated || out.ID == "" {
		t.Fatalf("POST %s = %d, %v: %s", path, status, err, raw)
	}
	return out.ID
}

func (f *uploadFlow) newItem(t *testing.T) string {
	t.Helper()
	return f.create(t, "/v1/instances/"+f.instance+"/items", map[string]any{"title": "files"})
}

// sql changes the database as time, or an administrator, would.
func (f *uploadFlow) sql(t *testing.T, query string) {
	t.Helper()
	if _, err := f.db.Exec(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func (f *uploadFlow) call(t *testing.T, method, path, key string, body any) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	switch b := body.(type) {
	case nil:
	case []byte:
		buf.Write(b)
	default:
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Error(err)
		}
	}
	status, _, got := request(t, method, f.base+path, map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json"}, buf.String())
	return status, got
}

// request sends a request without following redirects.
func request(t *testing.T, method, target string, headers map[string]string, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return 0, nil, ""
	}
	for k, v := range headers {
		if k != "Content-Length" {
			req.Header.Set(k, v)
		}
	}
	hc := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		t.Error(err)
		return 0, nil, ""
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Error(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func uploads(item string) string { return "/v1/items/" + item + "/attachments/uploads" }

func (f *uploadFlow) tryInit(t *testing.T, item, key, name, contentType string, size int) (int, *flowv1.InitWorkItemAttachmentUploadResponse) {
	t.Helper()
	in, err := wire.Marshal(&flowv1.InitWorkItemAttachmentUploadRequest{Filename: name, ContentType: contentType, SizeBytes: int64(size)})
	if err != nil {
		t.Error(err)
	}
	status, raw := f.call(t, http.MethodPost, uploads(item), key, in)
	var out flowv1.InitWorkItemAttachmentUploadResponse
	if status == http.StatusCreated {
		if err := wire.Unmarshal([]byte(raw), &out); err != nil {
			t.Error(err)
		}
	}
	return status, &out
}

func (f *uploadFlow) init(t *testing.T, item, name, contentType string, size int) *flowv1.InitWorkItemAttachmentUploadResponse {
	t.Helper()
	status, up := f.tryInit(t, item, f.writer, name, contentType, size)
	if status != http.StatusCreated {
		t.Fatalf("init = %d", status)
	}
	return up
}

func put(t *testing.T, up *flowv1.InitWorkItemAttachmentUploadResponse, data string) int {
	t.Helper()
	status, _, _ := request(t, up.GetMethod(), up.GetUploadUrl(), up.GetHeaders(), data)
	return status
}

func (f *uploadFlow) commit(t *testing.T, item, key, id string) (int, *flowv1.WorkItemAttachment) {
	t.Helper()
	status, raw := f.call(t, http.MethodPost, uploads(item)+"/"+id+"/commit", key, nil)
	var a flowv1.WorkItemAttachment
	if status == http.StatusOK {
		if err := wire.Unmarshal([]byte(raw), &a); err != nil {
			t.Error(err)
		}
	}
	return status, &a
}

// upload makes an attachment.
func (f *uploadFlow) upload(t *testing.T, item, name, contentType, data string) (*flowv1.InitWorkItemAttachmentUploadResponse, *flowv1.WorkItemAttachment) {
	t.Helper()
	up := f.init(t, item, name, contentType, len(data))
	if status := put(t, up, data); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	status, a := f.commit(t, item, f.writer, up.GetUploadId())
	if status != http.StatusOK {
		t.Fatalf("commit = %d", status)
	}
	return up, a
}

// download follows the redirect of a media URL and returns the storage's answer.
func (f *uploadFlow) download(t *testing.T, mediaURL string) (http.Header, string) {
	t.Helper()
	status, h, body := request(t, http.MethodGet, f.base+mediaURL, nil, "")
	if status != http.StatusFound || h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" || body != "" {
		t.Fatalf("GET %s = %d, %v, %q", mediaURL, status, h, body)
	}
	status, h, body = request(t, http.MethodGet, h.Get("Location"), nil, "")
	if status != http.StatusOK {
		t.Fatalf("GET from the storage = %d %s", status, body)
	}
	return h, body
}

func (f *uploadFlow) blobs() []string   { return f.bucket.Keys(f.prefix + "/flow/blobs/") }
func (f *uploadFlow) pending() []string { return f.bucket.Keys(f.prefix + "/flow/pending/") }

// empty waits until nothing is stored, and no quota used.
func (f *uploadFlow) empty(t *testing.T) {
	t.Helper()
	eventually(t, "all files are deleted", func() bool {
		if len(f.bucket.Keys("")) != 0 {
			return false
		}
		if f.quota == nil {
			return true
		}
		r, c := f.quota.used()
		return r == 0 && c == 0
	})
}

// wantQuota checks the quota, if there is one.
func (f *uploadFlow) wantQuota(t *testing.T, reserved, committed int64) {
	t.Helper()
	if f.quota == nil {
		return
	}
	if r, c := f.quota.used(); r != reserved || c != committed {
		t.Errorf("quota: %d reserved, %d committed, want %d and %d", r, c, reserved, committed)
	}
}

func (f *uploadFlow) remove(t *testing.T, item, id string) {
	t.Helper()
	if status, body := f.call(t, http.MethodDelete, "/v1/items/"+item+"/attachments/"+id, f.admin, nil); status != http.StatusNoContent {
		t.Fatalf("delete = %d %s", status, body)
	}
}

// TestDirectObjectUploadContract runs the whole contract of direct uploads, with an
// embedded Flow and a daemon, on both databases.
func TestDirectObjectUploadContract(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name  string
		start func(*testing.T, string, *s3test.Bucket) *uploadFlow
	}{{"Embedded", startEmbedded}, {"Connected", startConnected}} {
		for _, backend := range []string{"SQLite", "Postgres"} {
			t.Run(mode.name+"/"+backend, func(t *testing.T) {
				t.Parallel()
				dsn := filepath.Join(t.TempDir(), "flow.db")
				if backend == "Postgres" {
					dsn = newDatabase(t)
				}
				f := mode.start(t, dsn, s3test.New(t))
				for _, c := range []struct {
					name string
					run  func(*testing.T, *uploadFlow)
				}{
					{"ZeroProxiedBytes", uploadZeroProxied},
					{"SignedRequest", uploadSigned},
					{"ReplayAfterCommit", uploadReplay},
					{"SniffDowngradesSpoofedPictures", uploadSniff},
					{"DuplicateCommit", uploadDuplicateCommit},
					{"TransientStorageErrors", uploadTransient},
					{"StagingMutationRace", uploadMutation},
					{"InterruptedCopy", uploadInterruptedCopy},
					{"Denials", uploadDenials},
					{"QuotaRace", uploadQuotaRace},
					{"ExpiredUploads", uploadExpired},
					{"WorkItemCascade", uploadCascade},
					{"ClientAndCLI", uploadClients},
					{"RateLimit", uploadRateLimit}, // last: it uses up the limit
				} {
					t.Run(c.name, func(t *testing.T) {
						// The limit is for one minute; each case has its own.
						f.sql(t, `UPDATE attachment_uploads SET created_ms = 0`)
						f.bucket.Requests()
						c.run(t, f)
						f.bucket.Fail(nil)
						f.bucket.Before(nil)
						if !t.Failed() {
							f.empty(t)
						}
					})
				}
			})
		}
	}
}

func newDatabase(t *testing.T) string {
	t.Helper()
	admin, dsn := postgresDSN(t)
	name := "flow_direct_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	return dsn(name, "")
}

func uploadZeroProxied(t *testing.T, f *uploadFlow) {
	marker := "marker-" + rand.Text()
	data := strings.Repeat(marker, 20_000)
	f.received.Store(0)
	f.sent.Store(0)
	up, a := f.upload(t, f.item, "report.pdf", "application/pdf", data)
	if up.GetMethod() != http.MethodPut || up.GetHeaders()["Content-Length"] != fmt.Sprint(len(data)) || up.GetExpiresAt().AsTime().Before(time.Now()) ||
		!strings.Contains(up.GetUploadUrl(), "/"+f.prefix+"/flow/pending/"+up.GetUploadId()+"?") {
		t.Errorf("init = %v", up)
	}
	if a.GetFilename() != "report.pdf" || a.GetContentType() != "application/pdf" || a.GetSizeBytes() != int64(len(data)) || a.GetCreatedBy() != "writer" {
		t.Errorf("attachment = %v", a)
	}
	f.wantQuota(t, 0, int64(len(data)))
	if keys := f.blobs(); len(keys) != 1 || keys[0] != f.prefix+"/flow/blobs/"+a.GetId() || len(f.pending()) != 0 {
		t.Errorf("stored: %v, %v", keys, f.pending())
	}
	// Nothing but a picture shows in place, and nothing else was read.
	h, got := f.download(t, a.GetUrl())
	if got != data || h.Get("Content-Type") != "application/octet-stream" || h.Get("Content-Disposition") != "attachment; filename=report.pdf" {
		t.Errorf("download: %d bytes, %v", len(got), h)
	}
	for _, r := range f.bucket.Requests() {
		if r.Presigned && (r.Authorization || r.Cookie) {
			t.Errorf("credentials for the storage: %+v", r)
		}
		if !r.Presigned && (r.Received > 0 || r.Sent > 1000 || r.Method == http.MethodGet) {
			t.Errorf("Flow moved bytes itself: %+v", r)
		}
	}
	if in, out := f.received.Load(), f.sent.Load(); in > 4096 || out > 8192 {
		t.Errorf("%d bytes went into Flow and %d out of it", in, out)
	}
	for _, dir := range []string{f.disk, filepath.Dir(f.dsn)} {
		if dir == f.disk || !strings.HasPrefix(f.dsn, "postgres") {
			noMarker(t, dir, marker)
		}
	}
	f.remove(t, f.item, a.GetId())
	if status, _, _ := request(t, http.MethodGet, f.base+a.GetUrl(), nil, ""); status != http.StatusNotFound {
		t.Errorf("GET after the deletion = %d", status)
	}
}

// noMarker checks that no file below dir has marker.
func noMarker(t *testing.T, dir, marker string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if bytes.Contains(b, []byte(marker)) {
			t.Errorf("the file is on the disk: %s", p)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

func uploadSigned(t *testing.T, f *uploadFlow) {
	up := f.init(t, f.item, "a.txt", "text/plain", 5)
	change := func(old, by string) *flowv1.InitWorkItemAttachmentUploadResponse {
		return &flowv1.InitWorkItemAttachmentUploadResponse{Method: up.GetMethod(), UploadUrl: strings.Replace(up.GetUploadUrl(), old, by, 1), Headers: up.GetHeaders()}
	}
	for name, c := range map[string]struct {
		up   *flowv1.InitWorkItemAttachmentUploadResponse
		data string
	}{
		"longer":       {up, "hello!"},
		"shorter":      {up, "hell"},
		"other key":    {change("/pending/upl_", "/pending/upl_0"), "hello"},
		"blob key":     {change("/pending/", "/blobs/"), "hello"},
		"other fort":   {change(f.prefix, "fort-other"), "hello"},
		"other length": {change("X-Amz-Expires=900", "X-Amz-Expires=9000"), "hello"},
	} {
		if status := put(t, c.up, c.data); status != http.StatusForbidden {
			t.Errorf("%s: put = %d", name, status)
		}
	}
	if keys := f.bucket.Keys(""); len(keys) != 0 {
		t.Errorf("stored %v", keys)
	}
	if status, _ := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusConflict {
		t.Errorf("commit without a file = %d", status)
	}
	if status, _ := f.tryInit(t, f.item, f.writer, "big", "", 2*uploadQuota+1); status != http.StatusRequestEntityTooLarge {
		t.Errorf("init above the limit = %d", status)
	}
	if status, _ := f.tryInit(t, f.item, f.writer, "x", "", -1); status < 400 || status > 499 {
		t.Errorf("init with a negative size = %d", status)
	}
	// Files don't go through Flow.
	if status, _, _ := request(t, http.MethodPost, f.base+"/v1/items/"+f.item+"/attachments?filename=x", map[string]string{"Authorization": "Bearer " + f.writer}, "x"); status != http.StatusConflict {
		t.Errorf("upload through Flow = %d", status)
	}
	// An object of another size ends the upload.
	f.bucket.Set(f.prefix+"/flow/pending/"+up.GetUploadId(), "longer than five")
	if status, _ := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusConflict {
		t.Errorf("commit of another size = %d", status)
	}
	// An empty file is one too.
	_, a := f.upload(t, f.item, "empty", "", "")
	if _, got := f.download(t, a.GetUrl()); got != "" {
		t.Errorf("empty file = %q", got)
	}
	f.remove(t, f.item, a.GetId())
}

func uploadReplay(t *testing.T, f *uploadFlow) {
	up, a := f.upload(t, f.item, "a.png", "image/png", pngHead+"good")
	// The key is free again, so the storage takes the same size once more.
	if status := put(t, up, "<script>"+strings.Repeat("x", len(pngHead)+4-8)); status != http.StatusOK {
		t.Errorf("replayed put = %d", status)
	}
	if status, again := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusOK || again.GetId() != a.GetId() {
		t.Errorf("commit after the replay = %d, %v", status, again)
	}
	if h, got := f.download(t, a.GetUrl()); got != pngHead+"good" || h.Get("Content-Type") != "image/png" {
		t.Errorf("the replay changed the attachment: %q, %v", got, h)
	}
	if len(f.blobs()) != 1 {
		t.Errorf("blobs = %v", f.blobs())
	}
	// What was sent again is deleted once the URL has long expired.
	f.sql(t, `UPDATE object_deletions SET not_before_ms = 0 WHERE storage_key LIKE 'flow/pending/%'`)
	eventually(t, "the replayed file is deleted", func() bool { return len(f.pending()) == 0 })
	if len(f.blobs()) != 1 {
		t.Errorf("blobs after the sweep = %v", f.blobs())
	}
	f.remove(t, f.item, a.GetId())
}

func uploadSniff(t *testing.T, f *uploadFlow) {
	padding := strings.Repeat(" ", 10_000)
	for _, c := range []struct {
		declared, data, want string
		inline               bool
	}{
		{"image/png", pngHead + padding, "image/png", true},
		{"image/gif", "GIF89a" + padding, "image/gif", true},
		{"image/jpeg", "\xff\xd8\xff\xe0" + padding, "image/jpeg", true},
		{"image/webp", "RIFF\x00\x00\x00\x00WEBPVP8 " + padding, "image/webp", true},
		{"image/png", "<!DOCTYPE html><script>alert(1)</script>" + padding, "application/octet-stream", false},
		{"image/png", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>` + padding, "application/octet-stream", false},
		{"image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, "application/octet-stream", false},
		{"text/html", "<script>alert(1)</script>", "application/octet-stream", false},
		{"video/mp4", "video", "video/mp4", false},
	} {
		f.bucket.Requests()
		_, a := f.upload(t, f.item, "f", c.declared, c.data)
		var read []s3test.Request
		for _, r := range f.bucket.Requests() {
			if r.Method == http.MethodGet {
				read = append(read, r)
			}
		}
		if picture := c.declared != "image/svg+xml" && strings.HasPrefix(c.declared, "image/"); picture && (len(read) != 1 || read[0].Sent > 4096) || !picture && len(read) != 0 {
			t.Errorf("%s: Flow read %+v", c.declared, read)
		}
		h, got := f.download(t, a.GetUrl())
		disp := "attachment; filename=f"
		if c.inline {
			disp = "inline; filename=f"
		}
		if got != c.data || h.Get("Content-Type") != c.want || h.Get("Content-Disposition") != disp {
			t.Errorf("%s %.20q: %q, %q", c.declared, c.data, h.Get("Content-Type"), h.Get("Content-Disposition"))
		}
		if h, _ := f.download(t, a.GetDownloadUrl()); h.Get("Content-Disposition") != "attachment; filename=f" {
			t.Errorf("%s: download URL: %q", c.declared, h.Get("Content-Disposition"))
		}
		f.remove(t, f.item, a.GetId())
	}
}

func uploadDuplicateCommit(t *testing.T, f *uploadFlow) {
	up := f.init(t, f.item, "a", "", 5)
	if status := put(t, up, "hello"); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	ids := make([]string, 6)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			status, a := f.commit(t, f.item, f.writer, up.GetUploadId())
			if ids[i] = a.GetId(); status != http.StatusOK {
				t.Errorf("commit %d = %d", i, status)
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || id == "" {
			t.Errorf("attachments = %v", ids)
			break
		}
	}
	eventually(t, "only one copy is left", func() bool { return len(f.blobs()) == 1 })
	f.wantQuota(t, 0, 5)
	var n int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM work_item_attachments`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d attachments, %v", n, err)
	}
	f.remove(t, f.item, ids[0])
	// A late commit doesn't bring it back.
	if status, _ := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusNotFound {
		t.Errorf("commit after the deletion = %d", status)
	}
	f.empty(t)

	// The same at the same time: whatever the order, nothing stays.
	for range 5 {
		up, a := f.upload(t, f.item, "a", "", "hello")
		wg.Go(func() {
			if status, _ := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusOK && status != http.StatusNotFound {
				t.Errorf("commit during the deletion = %d", status)
			}
		})
		f.remove(t, f.item, a.GetId())
		wg.Wait()
	}
}

func uploadTransient(t *testing.T, f *uploadFlow) {
	const data = pngHead + "data"
	up := f.init(t, f.item, "a.png", "image/png", len(data))
	if status := put(t, up, data); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	staged := f.pending()
	for name, when := range map[string]func(s3test.Request) bool{
		"head":  func(r s3test.Request) bool { return r.Method == http.MethodHead },
		"sniff": func(r s3test.Request) bool { return r.Method == http.MethodGet },
		"copy":  func(r s3test.Request) bool { return r.Copy },
	} {
		for _, answer := range []int{500, 503, 403} {
			f.bucket.Fail(func(r s3test.Request) int {
				if when(r) {
					return answer
				}
				return 0
			})
			status, body := f.call(t, http.MethodPost, uploads(f.item)+"/"+up.GetUploadId()+"/commit", f.writer, nil)
			if status != http.StatusServiceUnavailable || strings.Contains(body, f.bucket.URL) {
				t.Errorf("%s answers %d: commit = %d %s", name, answer, status, body)
			}
			if now := f.pending(); len(now) != 1 || now[0] != staged[0] {
				t.Errorf("%s answers %d: staged = %v", name, answer, now)
			}
			f.wantQuota(t, int64(len(data)), 0)
		}
	}
	f.bucket.Fail(nil)
	status, a := f.commit(t, f.item, f.writer, up.GetUploadId())
	if status != http.StatusOK {
		t.Fatalf("commit = %d", status)
	}
	f.wantQuota(t, 0, int64(len(data)))

	// A deletion that fails is tried again, and gives the quota back only then.
	f.bucket.Fail(func(r s3test.Request) int {
		if r.Method == http.MethodDelete {
			return 503
		}
		return 0
	})
	f.remove(t, f.item, a.GetId())
	if len(f.blobs()) != 1 {
		t.Errorf("blobs = %v", f.blobs())
	}
	f.wantQuota(t, 0, int64(len(data)))
	f.bucket.Fail(nil)
	f.sql(t, `UPDATE object_deletions SET not_before_ms = 0`)
}

func uploadMutation(t *testing.T, f *uploadFlow) {
	const good = pngHead + "0123456789"
	evil := "<script>" + strings.Repeat("x", len(good)-8)
	for name, when := range map[string]func(s3test.Request) bool{
		"before the sniff": func(r s3test.Request) bool { return r.Method == http.MethodGet && !r.Presigned },
		"before the copy":  func(r s3test.Request) bool { return r.Copy },
	} {
		up := f.init(t, f.item, "a.png", "image/png", len(good))
		if status := put(t, up, good); status != http.StatusOK {
			t.Fatalf("put = %d", status)
		}
		staging := f.prefix + "/flow/pending/" + up.GetUploadId()
		var once sync.Once
		f.bucket.Before(func(r s3test.Request) {
			if when(r) {
				once.Do(func() { f.bucket.Set(staging, evil) })
			}
		})
		if status, _ := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusConflict {
			t.Errorf("%s: commit = %d", name, status)
		}
		if len(f.blobs()) != 0 {
			t.Errorf("%s: blobs = %v", name, f.blobs())
		}
		// The next commit checks what is there now.
		status, a := f.commit(t, f.item, f.writer, up.GetUploadId())
		if status != http.StatusOK || a.GetContentType() != "application/octet-stream" {
			t.Fatalf("%s: second commit = %d, %v", name, status, a)
		}
		if h, got := f.download(t, a.GetUrl()); got != evil || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
			t.Errorf("%s: %q, %v", name, got, h)
		}
		f.remove(t, f.item, a.GetId())
	}
	f.bucket.Before(nil)
	f.sql(t, `UPDATE object_deletions SET not_before_ms = 0`)
}

func uploadInterruptedCopy(t *testing.T, f *uploadFlow) {
	up := f.init(t, f.item, "a", "", 5)
	if status := put(t, up, "hello"); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	// The storage copies, but its answer is lost.
	f.bucket.Fail(func(r s3test.Request) int {
		if !r.Copy {
			return 0
		}
		f.bucket.Set(r.Key, "hello")
		return 500
	})
	for range 2 {
		if status, _ := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusServiceUnavailable {
			t.Errorf("commit = %d", status)
		}
	}
	orphans := f.blobs()
	if len(orphans) != 2 {
		t.Errorf("blobs = %v", orphans)
	}
	f.wantQuota(t, 5, 0)
	f.bucket.Fail(nil)
	status, a := f.commit(t, f.item, f.writer, up.GetUploadId())
	if status != http.StatusOK || len(f.blobs()) != 3 {
		t.Fatalf("commit = %d, blobs = %v", status, f.blobs())
	}
	f.sql(t, `UPDATE object_deletions SET not_before_ms = 0`)
	eventually(t, "the lost copies are deleted", func() bool { return len(f.blobs()) == 1 })
	if _, got := f.download(t, a.GetUrl()); got != "hello" {
		t.Errorf("attachment = %q", got)
	}
	f.wantQuota(t, 0, 5)
	f.remove(t, f.item, a.GetId())
}

func uploadDenials(t *testing.T, f *uploadFlow) {
	other := f.newItem(t)
	up := f.init(t, f.item, "a", "", 5)
	if status := put(t, up, "hello"); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	id := up.GetUploadId()
	for name, c := range map[string]struct {
		item, key, id string
		want          int
	}{
		"no key":        {f.item, "", id, http.StatusUnauthorized},
		"may only read": {f.item, f.reader, id, http.StatusForbidden},
		"other owner":   {f.item, f.worker, id, http.StatusNotFound},
		"admin":         {f.item, f.admin, id, http.StatusNotFound},
		"other item":    {other, f.writer, id, http.StatusNotFound},
		"no upload":     {f.item, f.writer, "upl_none", http.StatusNotFound},
	} {
		if status, _ := f.commit(t, c.item, c.key, c.id); status != c.want {
			t.Errorf("%s: commit = %d, want %d", name, status, c.want)
		}
	}
	for key, want := range map[string]int{"": http.StatusUnauthorized, f.reader: http.StatusForbidden} {
		if status, _ := f.tryInit(t, f.item, key, "a", "", 1); status != want {
			t.Errorf("init = %d, want %d", status, want)
		}
	}
	if status, _ := f.tryInit(t, "wi_none", f.writer, "a", "", 1); status != http.StatusNotFound && status != http.StatusForbidden {
		t.Errorf("init for no item = %d", status)
	}
	if len(f.blobs()) != 0 || len(f.pending()) != 1 {
		t.Errorf("stored: %v, %v", f.blobs(), f.pending())
	}

	// A Fort that shares the bucket neither sees nor deletes what is ours.
	neighbour := startNeighbour(t, f.bucket)
	if status, _ := neighbour.commit(t, neighbour.item, neighbour.writer, id); status != http.StatusNotFound {
		t.Errorf("commit in another Fort = %d", status)
	}
	theirs := neighbour.init(t, neighbour.item, "a", "", 5)
	if strings.Contains(theirs.GetUploadUrl(), "/"+f.prefix+"/") {
		t.Errorf("another Fort's URL = %s", theirs.GetUploadUrl())
	}
	neighbour.sql(t, `UPDATE attachment_uploads SET commit_by_ms = 0`)
	eventually(t, "the other Fort gives its upload up", func() bool {
		var n int
		return neighbour.db.QueryRow(`SELECT COUNT(*) FROM attachment_uploads`).Scan(&n) == nil && n == 0
	})
	status, a := f.commit(t, f.item, f.writer, id)
	if status != http.StatusOK {
		t.Fatalf("commit = %d", status)
	}
	f.remove(t, f.item, a.GetId())
}

// startNeighbour starts another Fort with the same bucket.
func startNeighbour(t *testing.T, bucket *s3test.Bucket) *uploadFlow {
	t.Helper()
	f := &uploadFlow{dsn: filepath.Join(t.TempDir(), "neighbour.db"), bucket: bucket, prefix: "fort-neighbour"}
	m, err := embed.Start(t.Context(), embed.Config{
		FortID: f.prefix, DatabaseDSN: f.dsn, RequireAuth: true, RequirePolicy: true, PolicyContent: uploadPolicy(),
		MediaSigningSecret: strings.Repeat("n", 32), MediaSweepInterval: 50 * time.Millisecond,
		MediaS3: &embed.MediaS3Config{Endpoint: bucket.URL, Bucket: s3test.Name, Region: s3test.Region,
			AccessKey: s3test.AccessKey, SecretKey: s3test.SecretKey, Direct: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(context.Background()) })
	f.front(t, m.Handler())
	f.fill(t)
	return f
}

func uploadQuotaRace(t *testing.T, f *uploadFlow) {
	if f.quota == nil {
		t.Skip("a daemon has no quota")
	}
	const size = uploadQuota * 3 / 10
	got := make([]int, 10)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() { got[i], _ = f.tryInit(t, f.item, f.writer, "a", "", size) })
	}
	wg.Wait()
	counts := map[int]int{}
	for _, status := range got {
		counts[status]++
	}
	if counts[http.StatusCreated] != 3 || counts[http.StatusInsufficientStorage] != 7 {
		t.Errorf("init = %v", counts)
	}
	f.wantQuota(t, 3*size, 0)
	// What nobody commits is given back.
	f.sql(t, `UPDATE attachment_uploads SET commit_by_ms = 0`)
	f.empty(t)
	if status, _ := f.tryInit(t, f.item, f.writer, "a", "", uploadQuota); status != http.StatusCreated {
		t.Errorf("init after the release = %d", status)
	}
	f.sql(t, `UPDATE attachment_uploads SET commit_by_ms = 0`)
}

func uploadExpired(t *testing.T, f *uploadFlow) {
	_, kept := f.upload(t, f.item, "kept", "", "kept")
	up := f.init(t, f.item, "a", "", 5)
	if status := put(t, up, "hello"); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	f.sql(t, `UPDATE attachment_uploads SET commit_by_ms = 0 WHERE attachment_id = ''`)
	if status, _ := f.commit(t, f.item, f.writer, up.GetUploadId()); status != http.StatusNotFound {
		t.Errorf("late commit = %d", status)
	}
	eventually(t, "the staged file is deleted", func() bool { return len(f.pending()) == 0 })
	// A PUT that arrives even later goes with the second deletion.
	if status := put(t, up, "hello"); status != http.StatusOK {
		t.Errorf("late put = %d", status)
	}
	eventually(t, "the deletion is queued again", func() bool {
		var n int
		err := f.db.QueryRow(`SELECT COUNT(*) FROM object_deletions WHERE storage_key = 'flow/pending/` + up.GetUploadId() + `' AND again_ms = 0 AND not_before_ms > 0`).Scan(&n)
		return err == nil && n == 1
	})
	if len(f.pending()) != 1 {
		t.Errorf("staged = %v", f.pending())
	}
	f.sql(t, `UPDATE object_deletions SET not_before_ms = 0`)
	eventually(t, "the late file is deleted", func() bool { return len(f.pending()) == 0 })
	// Only pending uploads expire.
	if len(f.blobs()) != 1 {
		t.Errorf("blobs = %v", f.blobs())
	}
	f.wantQuota(t, 0, 4)
	f.remove(t, f.item, kept.GetId())
}

func uploadCascade(t *testing.T, f *uploadFlow) {
	item := f.newItem(t)
	f.upload(t, item, "a", "", "one")
	f.upload(t, item, "b", "", "two")
	up := f.init(t, item, "c", "", 5)
	if status := put(t, up, "three"); status != http.StatusOK {
		t.Fatalf("put = %d", status)
	}
	if len(f.blobs()) != 2 || len(f.pending()) != 1 {
		t.Errorf("stored: %v, %v", f.blobs(), f.pending())
	}
	f.wantQuota(t, 5, 6)
	// Flow has no call for it, but whoever deletes an item leaves no files behind.
	f.sql(t, `DELETE FROM audit_events WHERE workflow_id = '`+item+`'`)
	f.sql(t, `DELETE FROM work_items WHERE id = '`+item+`'`)
	f.empty(t)
	if status, _ := f.commit(t, item, f.writer, up.GetUploadId()); status == http.StatusOK {
		t.Error("committed to a deleted item")
	}
}

// client is the Go client of writer.
func (f *uploadFlow) client(t *testing.T) *client.APIClient {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(f.writer), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := (&client.Options{BaseURL: f.base, TokenFile: token}).NewAPIClient(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func uploadClients(t *testing.T, f *uploadFlow) {
	c := f.client(t)
	data := strings.Repeat("client", 10_000)
	a, err := c.UploadAttachment(t.Context(), f.item, "notes.txt", "text/plain", strings.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.OpenAttachment(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || string(got) != data {
		t.Errorf("download = %d bytes, %v", len(got), err)
	}
	_ = r.Close()
	f.remove(t, f.item, a.ID)

	// A worker attaches with the CLI.
	f.received.Store(0)
	dir := t.TempDir()
	file, token := filepath.Join(dir, "shot.png"), filepath.Join(dir, "token")
	shot := pngHead + strings.Repeat("p", 50_000)
	for name, data := range map[string]string{file: shot, token: f.worker} {
		if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(binary(t), "items", "attach", f.item, file, "--url", f.base, "--token-file", token)
	cmd.Env = append(plainEnv(), "HOME="+dir, "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("flow items attach: %v: %s", err, out)
	}
	list, err := c.ListAttachments(t.Context(), f.item)
	if err != nil || len(list) != 1 || list[0].CreatedBy != "worker" || list[0].ContentType != "image/png" || list[0].SizeBytes != int64(len(shot)) {
		t.Fatalf("attachments = %+v, %v", list, err)
	}
	if h, got := f.download(t, list[0].URL); got != shot || h.Get("Content-Disposition") != "inline; filename=shot.png" {
		t.Errorf("download = %d bytes, %v", len(got), h)
	}
	if n := f.received.Load(); n > 4096 {
		t.Errorf("%d bytes went through Flow", n)
	}
	for _, r := range f.bucket.Requests() {
		if r.Presigned && r.Authorization {
			t.Errorf("credentials for the storage: %+v", r)
		}
	}
	f.remove(t, f.item, list[0].ID)
}

func uploadRateLimit(t *testing.T, f *uploadFlow) {
	for range 40 {
		if status, _ := f.tryInit(t, f.item, f.writer, "a", "", 0); status != http.StatusCreated {
			t.Fatalf("init = %d", status)
		}
	}
	status, h, _ := request(t, http.MethodPost, f.base+uploads(f.item), map[string]string{"Authorization": "Bearer " + f.writer}, `{"filename":"a"}`)
	if status != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Errorf("init above the limit = %d, %v", status, h)
	}
	if status, _ := f.tryInit(t, f.item, f.worker, "a", "", 0); status != http.StatusCreated {
		t.Errorf("init of somebody else = %d", status)
	}
	f.sql(t, `UPDATE attachment_uploads SET commit_by_ms = 0`)
}

// TestUploadsWithoutDirectStorage checks that clients fall back to an upload through
// Flow, whatever keeps the files there.
func TestUploadsWithoutDirectStorage(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*embed.Config, *s3test.Bucket){
		"directory": func(*embed.Config, *s3test.Bucket) {},
		"database":  func(c *embed.Config, _ *s3test.Bucket) { c.MediaInDatabase = true },
		"bucket": func(c *embed.Config, b *s3test.Bucket) {
			c.MediaS3 = &embed.MediaS3Config{Endpoint: b.URL, Bucket: s3test.Name, Region: s3test.Region, AccessKey: s3test.AccessKey, SecretKey: s3test.SecretKey}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &uploadFlow{dsn: filepath.Join(t.TempDir(), "flow.db"), bucket: s3test.New(t), quota: newQuota(uploadQuota)}
			cfg := embed.Config{FortID: "fort", DatabaseDSN: f.dsn, RequireAuth: true, RequirePolicy: true, PolicyContent: uploadPolicy(),
				DataDir: t.TempDir(), MediaSigningSecret: strings.Repeat("s", 32), MediaQuota: f.quota, MediaSweepInterval: 50 * time.Millisecond}
			change(&cfg, f.bucket)
			m, err := embed.Start(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Close(context.Background()) })
			f.front(t, m.Handler())
			f.fill(t)
			if status, _ := f.tryInit(t, f.item, f.writer, "a", "", 1); status != http.StatusNotImplemented {
				t.Errorf("init = %d", status)
			}
			c := f.client(t)
			for _, size := range []int64{9, -1} {
				a, err := c.UploadAttachment(t.Context(), f.item, "a.txt", "text/plain", strings.NewReader("some text"), size)
				if err != nil {
					t.Fatal(err)
				}
				f.wantQuota(t, 0, 9)
				r, err := c.OpenAttachment(t.Context(), a)
				if err != nil {
					t.Fatal(err)
				}
				if got, err := io.ReadAll(r); err != nil || string(got) != "some text" {
					t.Errorf("download = %q, %v", got, err)
				}
				_ = r.Close()
				f.remove(t, f.item, a.ID)
				f.empty(t) // the sweeper may have taken the file first
			}
			if _, err := c.UploadAttachment(t.Context(), f.item, "big", "", strings.NewReader(strings.Repeat("x", uploadQuota+1)), uploadQuota+1); err == nil || !strings.Contains(err.Error(), "507") {
				t.Errorf("upload above the quota: %v", err)
			}
			f.empty(t)
		})
	}
}
