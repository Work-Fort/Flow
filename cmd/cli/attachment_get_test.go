// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI_ItemsAttachmentGet(t *testing.T) {
	filename, downloadURL, size := "shot.png", "/media/att_1?exp=1&sig=ab", 9
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The base URL has a path, as behind a gateway.
		switch r.URL.RequestURI() {
		case "/flow/v1/items/wi_1/attachments/att_1":
			_, _ = fmt.Fprintf(w, `{"id":"att_1","work_item_id":"wi_1","filename":%q,"size_bytes":%d,"download_url":%q}`, filename, size, downloadURL)
		case "/flow/media/att_1?exp=1&sig=ab":
			_, _ = io.WriteString(w, "png-bytes")
		case "/flow/media/att_1?expired":
			http.Error(w, "media url expired", http.StatusForbidden)
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	get := func(args ...string) (string, error) {
		out, _, err := runCLI(t, srv.URL+"/flow", tok, append([]string{"items", "attachment", "get", "wi_1", "att_1"}, args...)...)
		return out, err
	}
	wantFile := func(path, want string) {
		t.Helper()
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", path, b, err, want)
		}
	}

	if out, err := get(); err != nil || !strings.Contains(out, "saved att_1 to shot.png (9 bytes)") {
		t.Fatalf("default: %q, %v", out, err)
	}
	wantFile("shot.png", "png-bytes")

	// The uploader's filename never replaces a file; -o does.
	if err := os.WriteFile("shot.png", []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := get(); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("existing file: %v", err)
	}
	wantFile("shot.png", "mine")
	if out, err := get("-o", "shot.png", "--json"); err != nil || !strings.Contains(out, `"path": "shot.png"`) {
		t.Errorf("-o: %q, %v", out, err)
	}
	wantFile("shot.png", "png-bytes")

	if err := os.Mkdir("sub", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := get("-o", "sub"); err != nil {
		t.Error(err)
	}
	wantFile("sub/shot.png", "png-bytes")
	if out, err := get("-o", "-"); err != nil || out != "png-bytes" {
		t.Errorf("-o -: %q, %v", out, err)
	}

	// A filename cannot leave the directory.
	for name, want := range map[string]string{"../../evil.txt": "evil.txt", "..": "att_1"} {
		filename = name
		if _, err := get(); err != nil {
			t.Errorf("%q: %v", name, err)
		}
		wantFile(want, "png-bytes")
	}

	// Failed downloads leave no file, and other hosts get no credentials.
	size = 10
	if _, err := get("-o", "short"); err == nil || !strings.Contains(err.Error(), "got 9 bytes, want 10") {
		t.Errorf("short download: %v", err)
	}
	size = 9
	for u, want := range map[string]string{
		"/media/att_1?expired": "media url expired", "": "no download URL", "http://other.example/x": "no download URL", "//other.example/x": "no download URL", ".other.example/x": "no download URL",
	} {
		downloadURL = u
		if _, err := get("-o", "short"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("download_url %q: %v", u, err)
		}
	}
	if _, err := os.Stat("short"); !os.IsNotExist(err) {
		t.Errorf("a failed download left a file: %v", err)
	}
}
