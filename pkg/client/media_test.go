// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"encoding/json"
	"encoding/pem"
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
	"testing"
	"time"
)

func TestListAttachments_BothForms(t *testing.T) {
	const meta = `"id":"att_1","work_item_id":"wi_1","filename":"a.mp4","content_type":"video/mp4","source":"upload",` +
		`"created_at":"2026-12-24T00:00:00.5Z","url":"/media/att_1","url_expires_at":"2026-12-24T01:00:00Z"`
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"proto":       {`{"attachments":[{` + meta + `,"size_bytes":"5368709120"}]}`, 1},
		"proto empty": {`{}`, 0},
		"array":       {`[{` + meta + `,"size_bytes":5368709120}]`, 1},
		"array empty": {`[]`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/items/wi_1/attachments" {
					t.Errorf("path %s", r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := &APIClient{baseURL: srv.URL, httpClient: srv.Client()}
			list, err := c.ListAttachments(context.Background(), "wi_1")
			if err != nil || list == nil || len(list) != tc.want {
				t.Fatalf("list = %+v, %v", list, err)
			}
			if tc.want == 0 {
				return
			}
			a := list[0]
			if a.ID != "att_1" || a.SizeBytes != 5368709120 || a.URL != "/media/att_1" ||
				!a.CreatedAt.Equal(time.Date(2026, 12, 24, 0, 0, 0, 5e8, time.UTC)) || a.URLExpiresAt.IsZero() {
				t.Errorf("attachment = %+v", a)
			}
		})
	}
}

// uploadVectors is contract-tests/flow_attachment_uploads.json of Proto.
type uploadVectors struct {
	Uploads []struct {
		ID   string
		Init struct {
			Route    string
			Request  map[string]string
			Response map[string]any
		}
		Commits []struct {
			Route    string
			Response map[string]any
		}
	}
}

// TestUploadVectors plays Flow and the object storage as Proto describes them.
func TestUploadVectors(t *testing.T) {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "flow_attachment_uploads.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v uploadVectors
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Uploads) == 0 {
		t.Fatalf("%d uploads, %v", len(v.Uploads), err)
	}
	for _, u := range v.Uploads {
		t.Run(u.ID, func(t *testing.T) {
			size, _ := strconv.ParseInt(u.Init.Request["size_bytes"], 10, 64)
			if size > 1<<20 {
				size = 1 << 20 // the vectors only name the size
				u.Init.Request["size_bytes"] = strconv.FormatInt(size, 10)
			}
			var calls []string
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.Method == http.MethodPut {
					calls = append(calls, "PUT")
					if r.Header.Get("Authorization") != "" || int64(len(body)) != size || r.ContentLength != size ||
						r.Header.Get("Content-Type") != "application/octet-stream" {
						t.Errorf("put = %d bytes, %v", len(body), r.Header)
					}
					return
				}
				calls = append(calls, r.Method+" "+r.URL.Path)
				if r.Header.Get("Authorization") != "Bearer secret" {
					t.Errorf("%s without credentials", r.URL.Path)
				}
				if !strings.HasSuffix(r.URL.Path, "/commit") {
					var got map[string]string
					want := maps.Clone(u.Init.Request)
					delete(want, "sha256") // optional, and not sent
					if err := json.Unmarshal(body, &got); err != nil || !maps.Equal(got, want) {
						t.Errorf("init = %s, %v, want %v", body, err, want)
					}
					answer := maps.Clone(u.Init.Response)
					answer["upload_url"] = srv.URL + "/storage"
					_ = json.NewEncoder(w).Encode(answer)
					return
				}
				// Every answer but the last is lost.
				n := len(calls) - 3
				if n < len(u.Commits)-1 {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				_ = json.NewEncoder(w).Encode(u.Commits[n].Response)
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			a, err := c.UploadAttachment(t.Context(), "wi_6450fabc", u.Init.Request["filename"], u.Init.Request["content_type"],
				strings.NewReader(strings.Repeat("x", int(size))), size)
			if err != nil {
				t.Fatal(err)
			}
			last := u.Commits[len(u.Commits)-1].Response
			if a.ID != last["id"] || a.URL != last["url"] || a.DownloadURL != last["download_url"] || strconv.FormatInt(a.SizeBytes, 10) != last["size_bytes"] {
				t.Errorf("attachment = %+v, want %v", a, last)
			}
			want := []string{u.Init.Route, "PUT"}
			for _, c := range u.Commits {
				want = append(want, c.Route)
			}
			if !slices.Equal(calls, want) {
				t.Errorf("calls = %v, want %v", calls, want)
			}
		})
	}
}

func testClient(t *testing.T, base string) *APIClient {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := (&Options{BaseURL: base, TokenFile: token}).NewAPIClient(10 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A file only goes through Flow when Flow says so, and then it is whole.
func TestUploadFallback(t *testing.T) {
	for status, falls := range map[int]bool{404: true, 405: true, 501: true, 403: false, 409: false, 413: false, 429: false, 503: false, 507: false} {
		through := ""
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/uploads") {
				w.WriteHeader(status)
				return
			}
			b, _ := io.ReadAll(r.Body)
			through = string(b)
			_, _ = io.WriteString(w, `{"id":"att_1","size_bytes":5}`)
		}))
		_, err := testClient(t, srv.URL).UploadAttachment(t.Context(), "wi_1", "a", "", strings.NewReader("hello"), 5)
		if falls != (err == nil) || falls != (through == "hello") {
			t.Errorf("%d: %v, %q went through Flow", status, err, through)
		}
		srv.Close()
	}
}

// The errors of the storage don't show its URLs, which are secrets, and it never
// gets the caller's credentials.
func TestStorageSecrets(t *testing.T) {
	refuse := http.StatusForbidden
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the storage got credentials")
		}
		w.WriteHeader(refuse)
		_, _ = io.WriteString(w, "bytes")
	}))
	defer storage.Close()
	target := storage.URL + "/a?X-Amz-Signature=s"
	flow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/media/") {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"upload_id": "upl_1", "upload_url": target, "method": "PUT"})
	}))
	defer flow.Close()
	c := testClient(t, flow.URL)
	check := func(what string, err error) {
		t.Helper()
		if err == nil || strings.Contains(err.Error(), "X-Amz") {
			t.Errorf("%s: %v", what, err)
		}
	}
	try := func(what string) {
		t.Helper()
		_, err := c.UploadAttachment(t.Context(), "wi_1", "a", "", strings.NewReader("x"), 1)
		check(what+": upload", err)
		for _, u := range []string{"/media/att_1", target} {
			_, err := c.OpenAttachment(t.Context(), &Attachment{ID: "att_1", DownloadURL: u})
			check(what+": download", err)
		}
	}
	try("unknown certificate")
	c.opts.CACert = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(c.opts.CACert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: storage.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	try("refused")
	refuse = http.StatusOK
	for _, u := range []string{"/media/att_1", target} {
		r, err := c.OpenAttachment(t.Context(), &Attachment{ID: "att_1", DownloadURL: u})
		if err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(r); err != nil || string(b) != "bytes" {
			t.Errorf("download = %q, %v", b, err)
		}
		_ = r.Close()
	}
}
