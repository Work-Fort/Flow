// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestUIHealth_ServiceUnavailable_NoEmbed(t *testing.T) {
	mux := http.NewServeMux()
	registerUIRoutes(mux, fstest.MapFS{}, "v0.10.3")

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/health", nil)
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("cache-control = %q, want no-cache", got)
	}
	var body struct {
		Status  string `json:"status"`
		Name    string `json:"name"`
		Label   string `json:"label"`
		Route   string `json:"route"`
		Display string `json:"display"`
		Version string `json:"version"`
		UIHash  string `json:"ui_hash"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Name != "flow" || body.Label != "Flow" || body.Route != "/flow" || body.Display != "nav" || body.Version != "v0.10.3" || body.UIHash != "" {
		t.Errorf("manifest = %+v", body)
	}
}

func TestUIHealth_OK_WhenRemoteEntryPresent(t *testing.T) {
	fsys := fstest.MapFS{
		"remoteEntry.js":    &fstest.MapFile{Data: []byte("/* MF entry */")},
		"assets/app-123.js": &fstest.MapFile{Data: []byte("console.log(1)")},
	}
	mux := http.NewServeMux()
	registerUIRoutes(mux, mustSub(t, fsys), "v0.10.4")

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/health", nil)
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("cache-control = %q, want no-cache", got)
	}
	var body struct {
		Status  string `json:"status"`
		Name    string `json:"name"`
		Label   string `json:"label"`
		Route   string `json:"route"`
		Display string `json:"display"`
		Version string `json:"version"`
		UIHash  string `json:"ui_hash"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Name != "flow" || body.Label != "Flow" || body.Route != "/flow" || body.Display != "nav" || body.Version != "v0.10.4" {
		t.Errorf("manifest = %+v", body)
	}
	if len(body.UIHash) != 16 {
		t.Errorf("ui_hash len = %d (%q), want 16 hex chars", len(body.UIHash), body.UIHash)
	}

	mux2 := http.NewServeMux()
	fsys["assets/app-123.js"] = &fstest.MapFile{Data: []byte("console.log(2)")}
	registerUIRoutes(mux2, mustSub(t, fsys), "v0.10.4")
	rr2 := httptest.NewRecorder()
	mux2.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/ui/health", nil))
	var body2 struct {
		UIHash string `json:"ui_hash"`
	}
	_ = json.NewDecoder(rr2.Body).Decode(&body2)
	if body2.UIHash == "" || body2.UIHash == body.UIHash {
		t.Errorf("ui_hash should change on asset modification (%q vs %q)", body.UIHash, body2.UIHash)
	}
}

func TestUI_RemoteEntryServed(t *testing.T) {
	fsys := fstest.MapFS{
		"remoteEntry.js": &fstest.MapFile{Data: []byte("ENTRYBODY")},
	}
	mux := http.NewServeMux()
	registerUIRoutes(mux, mustSub(t, fsys), "")

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/remoteEntry.js", nil)
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Body.String() != "ENTRYBODY" {
		t.Fatalf("status=%d body=%q", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("cache-control = %q, want no-cache", got)
	}
}

func TestUI_AssetsCacheImmutable(t *testing.T) {
	fsys := fstest.MapFS{
		"assets/app-abc.js": &fstest.MapFile{Data: []byte("X")},
	}
	mux := http.NewServeMux()
	registerUIRoutes(mux, mustSub(t, fsys), "")

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/assets/app-abc.js", nil)
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("cache-control = %q", got)
	}
}

func TestUI_UnknownPathFallsBackToIndexHTML(t *testing.T) {
	fsys := fstest.MapFS{
		"remoteEntry.js": &fstest.MapFile{Data: []byte("/* MF entry */")},
		"index.html":     &fstest.MapFile{Data: []byte("<html>SPA</html>")},
	}
	mux := http.NewServeMux()
	registerUIRoutes(mux, mustSub(t, fsys), "")

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/some/spa/route", nil)
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (SPA fallback)", rr.Code)
	}
	if body := rr.Body.String(); !strings.Contains(body, "SPA") {
		t.Errorf("body = %q, want index.html content", body)
	}
}

func mustSub(t *testing.T, fsys fs.FS) fs.FS {
	t.Helper()
	sub, err := fs.Sub(fsys, ".")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	return sub
}
