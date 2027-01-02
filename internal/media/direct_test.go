// SPDX-License-Identifier: Apache-2.0
package media_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/media/s3test"
)

func directStore(t *testing.T, b *s3test.Bucket) *media.S3Store {
	t.Helper()
	s, err := media.NewS3Store(media.S3Config{Endpoint: b.URL, Bucket: s3test.Name, Prefix: "fort 1/é", Region: s3test.Region,
		AccessKey: s3test.AccessKey, SecretKey: s3test.SecretKey, Direct: true})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func send(t *testing.T, method, target string, headers map[string]string, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		if k != "Content-Length" {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// What the presigned PUT signs can't be changed: size, type, key, and that the
// object is new.
func TestPresignPut(t *testing.T) {
	b := s3test.New(t)
	s := directStore(t, b)
	sum := sha256.Sum256([]byte("hello"))
	put, err := s.PresignPut("flow/pending/upl_1", 5, hex.EncodeToString(sum[:]), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if put.Headers["Content-Length"] != "5" || put.Headers["Content-Type"] != "application/octet-stream" || put.Headers["If-None-Match"] != "*" {
		t.Errorf("headers = %v", put.Headers)
	}
	with := func(k, v string) map[string]string {
		h := map[string]string{}
		for k, v := range put.Headers {
			h[k] = v
		}
		if v == "" {
			delete(h, k)
		} else {
			h[k] = v
		}
		return h
	}
	for name, c := range map[string]struct {
		url, body string
		headers   map[string]string
		want      int
	}{
		"longer body":     {put.URL, "hello!", put.Headers, 403},
		"shorter body":    {put.URL, "hell", put.Headers, 403},
		"other type":      {put.URL, "hello", with("Content-Type", "text/html"), 403},
		"no create-only":  {put.URL, "hello", with("If-None-Match", ""), 403},
		"other key":       {strings.Replace(put.URL, "upl_1", "upl_2", 1), "hello", put.Headers, 403},
		"blob key":        {strings.Replace(put.URL, "pending", "blobs", 1), "hello", put.Headers, 403},
		"longer lifetime": {strings.Replace(put.URL, "X-Amz-Expires=60", "X-Amz-Expires=600", 1), "hello", put.Headers, 403},
		"other bytes":     {put.URL, "jello", put.Headers, 400},
	} {
		if got, _, body := send(t, http.MethodPut, c.url, c.headers, c.body); got != c.want {
			t.Errorf("%s: %d %s, want %d", name, got, body, c.want)
		}
	}
	if keys := b.Keys(""); len(keys) != 0 {
		t.Fatalf("stored %v", keys)
	}
	if got, _, body := send(t, http.MethodPut, put.URL, put.Headers, "hello"); got != 200 {
		t.Fatalf("put: %d %s", got, body)
	}
	if got, _, _ := send(t, http.MethodPut, put.URL, put.Headers, "hello"); got != 412 {
		t.Errorf("second put: %d", got)
	}
	if got, ok := b.Get("fort 1/é/flow/pending/upl_1"); !ok || got != "hello" {
		t.Errorf("object = %q, %v; keys %v", got, ok, b.Keys(""))
	}
	if _, err := s.PresignPut("k", media.MaxDirectBytes+1, "", time.Minute); err == nil {
		t.Error("presigned more than S3 takes")
	}
	if _, err := s.PresignPut("../other", 1, "", time.Minute); err == nil {
		t.Error("presigned a key outside the prefix")
	}
}

func TestHeadReadCopy(t *testing.T) {
	ctx := context.Background()
	b := s3test.New(t)
	s := directStore(t, b)
	const at = "fort 1/é/flow/"
	if _, err := s.Head(ctx, "flow/a"); !errors.Is(err, media.ErrNotFound) {
		t.Errorf("head of nothing: %v", err)
	}
	b.Set(at+"a", strings.Repeat("x", 10000))
	info, err := s.Head(ctx, "flow/a")
	if err != nil || info.Size != 10000 {
		t.Fatalf("head = %+v, %v", info, err)
	}
	b.Requests()
	if head, err := s.ReadStart(ctx, "flow/a", info.ETag); err != nil || len(head) != media.SniffBytes {
		t.Errorf("start = %d bytes, %v", len(head), err)
	}
	if r := b.Requests(); len(r) != 1 || r[0].Sent != media.SniffBytes {
		t.Errorf("the storage sent %+v", r)
	}
	if err := s.Copy(ctx, "flow/a", info.ETag, "flow/b"); err != nil {
		t.Errorf("copy: %v", err)
	}
	if got, _ := b.Get(at + "b"); len(got) != 10000 {
		t.Errorf("copied %d bytes", len(got))
	}
	b.Set(at+"a", "other")
	if err := s.Copy(ctx, "flow/a", info.ETag, "flow/c"); !errors.Is(err, media.ErrChanged) {
		t.Errorf("copy of a changed object: %v", err)
	}
	if _, err := s.ReadStart(ctx, "flow/a", info.ETag); !errors.Is(err, media.ErrChanged) {
		t.Errorf("read of a changed object: %v", err)
	}
	if _, ok := b.Get(at + "c"); ok {
		t.Error("the changed object was copied")
	}
	for _, status := range []int{403, 500, 503} {
		b.Fail(func(s3test.Request) int { return status })
		if _, err := s.Head(ctx, "flow/a"); err == nil || errors.Is(err, media.ErrNotFound) {
			t.Errorf("head with %d: %v", status, err)
		}
		if err := s.Copy(ctx, "flow/a", info.ETag, "flow/c"); err == nil || errors.Is(err, media.ErrChanged) {
			t.Errorf("copy with %d: %v", status, err)
		}
	}
}

// S3 can answer a copy with 200 and an error in the body.
func TestCopyErrorInBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<?xml version="1.0"?><Error><Code>InternalError</Code></Error>`)
	}))
	defer srv.Close()
	s, err := media.NewS3Store(media.S3Config{Endpoint: srv.URL, Bucket: "b", AccessKey: "a", SecretKey: "s", Direct: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Copy(context.Background(), "a", `"e"`, "b"); err == nil {
		t.Error("a failed copy counts as done")
	}
}

func TestDirectServe(t *testing.T) {
	b := s3test.New(t)
	s := directStore(t, b)
	b.Set("fort 1/é/flow/blobs/att_1", "bytes")
	for name, c := range map[string]struct {
		o        media.Object
		ct, disp string
	}{
		"checked picture":  {media.Object{ContentType: "image/png", InlineSafe: true, Filename: "a b.png"}, "image/png", `inline; filename="a b.png"`},
		"picture download": {media.Object{ContentType: "image/png", InlineSafe: true, Disposition: "attachment"}, "image/png", "attachment"},
		"claimed picture":  {media.Object{ContentType: "image/png"}, "image/png", "attachment"},
		"html":             {media.Object{ContentType: "text/html; charset=utf-8", InlineSafe: true, Filename: "x.html"}, "application/octet-stream", "attachment; filename=x.html"},
		"svg":              {media.Object{ContentType: "image/svg+xml", InlineSafe: true}, "application/octet-stream", "attachment"},
		"xml":              {media.Object{ContentType: "application/xml"}, "application/octet-stream", "attachment"},
		"pdf":              {media.Object{ContentType: "application/pdf"}, "application/octet-stream", "attachment"},
		"video":            {media.Object{ContentType: "video/mp4"}, "video/mp4", "attachment"},
		"no type":          {media.Object{}, "application/octet-stream", "attachment"},
	} {
		c.o.Key, c.o.ID, c.o.TTL = "flow/blobs/att_1", "att_1", time.Hour
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := httptest.NewRecorder()
			s.Serve(w, httptest.NewRequest(method, "/media/att_1", nil), c.o)
			h := w.Header()
			if w.Code != http.StatusFound || h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" || w.Body.Len() != 0 {
				t.Fatalf("%s %s: %d %v %q", name, method, w.Code, h, w.Body)
			}
			u, _ := url.Parse(h.Get("Location"))
			if u.Query().Get("X-Amz-Expires") != "900" {
				t.Errorf("%s: expires = %s", name, u.Query().Get("X-Amz-Expires"))
			}
			status, got, body := send(t, method, h.Get("Location"), nil, "")
			if status != 200 || got.Get("Content-Type") != c.ct || got.Get("Content-Disposition") != c.disp || (method == http.MethodGet && body != "bytes") {
				t.Errorf("%s %s: %d %q %q %q", name, method, status, got.Get("Content-Type"), got.Get("Content-Disposition"), body)
			}
			inline := strings.Replace(h.Get("Location"), "=attachment", "=inline", 1)
			if inline != h.Get("Location") {
				if status, _, _ := send(t, method, inline, nil, ""); status != 403 {
					t.Errorf("%s: changed disposition: %d", name, status)
				}
			}
		}
	}
	w := httptest.NewRecorder()
	s.Serve(w, httptest.NewRequest(http.MethodGet, "/media/att_1", nil), media.Object{Key: "flow/blobs/att_1", TTL: 20 * time.Second})
	if u, _ := url.Parse(w.Header().Get("Location")); u.Query().Get("X-Amz-Expires") != "20" {
		t.Errorf("the presigned URL outlives Flow's: %s", u.Query().Get("X-Amz-Expires"))
	}
}

func TestDirectNeedsKeys(t *testing.T) {
	if _, err := media.NewS3Store(media.S3Config{Endpoint: "https://s3.example.com", Bucket: "b", Direct: true}); err == nil {
		t.Error("a direct store without keys")
	}
}

func TestDBStore(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := media.NewDBStore(db)
	big := bytes.Repeat([]byte("0123456789"), 250_000) // three parts
	for name, c := range map[string]struct {
		data []byte
		size int64
	}{"big": {big, int64(len(big))}, "unknown": {big[:1<<20], -1}, "empty": {nil, 0}} {
		if err := s.Put(ctx, name, bytes.NewReader(c.data), c.size, ""); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rc, err := s.Open(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, c.data) {
			t.Errorf("%s: read %d bytes, %v", name, len(got), err)
		}
	}
	if err := s.Put(ctx, "short", strings.NewReader("abc"), 4, ""); err == nil {
		t.Error("stored a file that was cut off")
	}
	if _, err := s.Open(ctx, "short"); !errors.Is(err, media.ErrNotFound) {
		t.Errorf("open a file that was cut off: %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Range", "bytes=1048570-1048589")
	w := httptest.NewRecorder()
	s.Serve(w, r, media.Object{Key: "big", ID: "att_1", ContentType: "video/mp4"})
	if w.Code != http.StatusPartialContent || w.Body.String() != "01234567890123456789" || w.Header().Get("ETag") != `"att_1"` {
		t.Errorf("range: %d %q", w.Code, w.Body)
	}
	for range 2 {
		if err := s.Delete(ctx, "big"); err != nil {
			t.Fatal(err)
		}
	}
	w = httptest.NewRecorder()
	s.Serve(w, httptest.NewRequest(http.MethodGet, "/", nil), media.Object{Key: "big"})
	if w.Code != http.StatusNotFound {
		t.Errorf("deleted file: %d", w.Code)
	}
}
