// SPDX-License-Identifier: Apache-2.0
package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSignerRoundTrip(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, err := NewSigner([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	s.WithClock(func() time.Time { return now })
	raw, exp := s.URL("att_1", time.Minute, "")
	if !exp.Equal(now.Add(time.Minute)) {
		t.Fatalf("exp = %v", exp)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Path != "/media/att_1" {
		t.Fatalf("url = %q, %v", raw, err)
	}
	q := u.Query()
	if err := s.Verify("att_1", q.Get("exp"), q.Get("sig"), ""); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := s.Verify("att_2", q.Get("exp"), q.Get("sig"), ""); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("other id: %v", err)
	}
	if err := s.Verify("att_1", q.Get("exp"), q.Get("sig"), DispositionAttachment); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("added disposition: %v", err)
	}
	later := strconv.FormatInt(exp.Unix()+3600, 10)
	if err := s.Verify("att_1", later, q.Get("sig"), ""); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("extended exp: %v", err)
	}
	tampered := []byte(q.Get("sig"))
	tampered[0] ^= 1
	if err := s.Verify("att_1", q.Get("exp"), string(tampered), ""); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered: %v", err)
	}
	if err := s.Verify("att_1", "x", q.Get("sig"), ""); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("bad exp: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if err := s.Verify("att_1", q.Get("exp"), q.Get("sig"), ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}

	raw, _ = s.URL("att_1", 100*time.Hour, DispositionAttachment)
	u, _ = url.Parse(raw)
	q = u.Query()
	if q.Get("disposition") != DispositionAttachment {
		t.Fatalf("disposition missing: %q", raw)
	}
	if e, _ := strconv.ParseInt(q.Get("exp"), 10, 64); e != now.Add(MaxURLTTL).Unix() {
		t.Fatalf("ttl not capped: %d", e)
	}
	if err := s.Verify("att_1", q.Get("exp"), q.Get("sig"), DispositionAttachment); err != nil {
		t.Fatalf("verify attachment: %v", err)
	}
	if _, err := NewSigner(nil); err == nil {
		t.Fatal("empty secret accepted")
	}
}

func TestLoadOrCreateSecret(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "media.key")
	a, err := LoadOrCreateSecret(p)
	if err != nil || len(a) != 64 {
		t.Fatalf("create = %q, %v", a, err)
	}
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", st, err)
	}
	b, err := LoadOrCreateSecret(p)
	if err != nil || !bytes.Equal(a, b) {
		t.Fatalf("reload = %q, %v", b, err)
	}
}

// serveCases checks Range, If-Range, If-None-Match and HEAD against store,
// which holds content under key "wi_1/att_1".
func serveCases(t *testing.T, store Store, content []byte) {
	t.Helper()
	o := Object{Key: "wi_1/att_1", ID: "att_1", Filename: "cut.mp4", ContentType: "video/mp4", ModTime: time.Unix(1_800_000_000, 0)}
	do := func(method string, h map[string]string, oo Object) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/media/att_1", nil)
		for k, v := range h {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		store.Serve(w, r, oo)
		return w
	}
	w := do(http.MethodGet, nil, o)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), content) || w.Header().Get("ETag") != `"att_1"` ||
		w.Header().Get("Accept-Ranges") != "bytes" || w.Header().Get("Content-Type") != "video/mp4" ||
		!strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("full: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	w = do(http.MethodGet, map[string]string{"Range": "bytes=2-5"}, o)
	if w.Code != http.StatusPartialContent || w.Body.String() != string(content[2:6]) ||
		w.Header().Get("Content-Range") != "bytes 2-5/"+strconv.Itoa(len(content)) {
		t.Fatalf("range: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	w = do(http.MethodGet, map[string]string{"Range": "bytes=2-5", "If-Range": `"att_1"`}, o)
	if w.Code != http.StatusPartialContent || w.Body.String() != string(content[2:6]) {
		t.Fatalf("if-range match: %d %q", w.Code, w.Body.String())
	}
	w = do(http.MethodGet, map[string]string{"Range": "bytes=2-5", "If-Range": `"other"`}, o)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), content) {
		t.Fatalf("if-range mismatch: %d %q", w.Code, w.Body.String())
	}
	w = do(http.MethodGet, map[string]string{"If-None-Match": `"att_1"`}, o)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("if-none-match: %d %q", w.Code, w.Body.String())
	}
	w = do(http.MethodHead, nil, o)
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Length") != strconv.Itoa(len(content)) {
		t.Fatalf("head: %d %v", w.Code, w.Header())
	}
	dl := o
	dl.Disposition = DispositionAttachment
	w = do(http.MethodGet, nil, dl)
	if cd := w.Header().Get("Content-Disposition"); cd != `attachment; filename=cut.mp4` {
		t.Fatalf("disposition = %q", cd)
	}
	missing := o
	missing.Key = "wi_1/none"
	if w = do(http.MethodGet, nil, missing); w.Code != http.StatusNotFound {
		t.Fatalf("missing: %d", w.Code)
	}
}

func TestFSStore(t *testing.T) {
	ctx := context.Background()
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("0123456789abcdef")
	if err := s.Put(ctx, "wi_1/att_1", bytes.NewReader(content), int64(len(content)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "wi_1/short", bytes.NewReader(content), 99, ""); err == nil {
		t.Fatal("short write accepted")
	}
	if err := s.Put(ctx, "../escape", bytes.NewReader(content), -1, ""); err == nil {
		t.Fatal("escaping key accepted")
	}
	rc, err := s.Open(ctx, "wi_1/att_1")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, content) {
		t.Fatalf("open = %q", got)
	}
	serveCases(t, s, content)
	if err := s.Delete(ctx, "wi_1/att_1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "wi_1/att_1"); err != nil {
		t.Fatalf("delete twice: %v", err)
	}
	if _, err := s.Open(ctx, "wi_1/att_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open deleted: %v", err)
	}
}

// fakeS3 is an in-memory bucket that checks requests are signed.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/") {
		http.Error(w, "unsigned", http.StatusForbidden)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		f.objects[r.URL.Path] = b
	case http.MethodDelete:
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet, http.MethodHead:
		b, ok := f.objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"md5"`)
		http.ServeContent(w, r, "", time.Unix(1_800_000_000, 0), bytes.NewReader(b))
	}
}

func TestS3Store(t *testing.T) {
	ctx := context.Background()
	fake := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	s, err := NewS3Store(S3Config{Endpoint: srv.URL, Bucket: "media", Prefix: "flow", AccessKey: "AK", SecretKey: "SK"})
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("0123456789abcdef")
	if err := s.Put(ctx, "wi_1/att_1", bytes.NewReader(content), int64(len(content)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.objects["/media/flow/wi_1/att_1"]; !ok {
		t.Fatalf("objects = %v", fake.objects)
	}
	rc, err := s.Open(ctx, "wi_1/att_1")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, content) {
		t.Fatalf("open = %q", got)
	}
	serveCases(t, s, content)
	if err := s.Delete(ctx, "wi_1/att_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, "wi_1/att_1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open deleted: %v", err)
	}
	if _, err := NewS3Store(S3Config{Endpoint: "ftp://x", Bucket: "b"}); err == nil {
		t.Fatal("bad endpoint accepted")
	}
}
