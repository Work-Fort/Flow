// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

// assertManifestWire checks the raw /ui/health body uses exact snake_case
// ProtoJSON keys, never camelCase, and round-trips through wire.Unmarshal.
func assertManifestWire(t *testing.T, raw []byte, wantHash bool) *commonv1.ServiceManifest {
	t.Helper()
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("decode keys: %v (body=%s)", err, raw)
	}
	for _, k := range []string{"status", "name", "label", "route", "display", "version"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("missing key %q in %s", k, raw)
		}
	}
	if _, ok := keys["ui_hash"]; ok != wantHash {
		t.Errorf("ui_hash present = %v, want %v (body=%s)", ok, wantHash, raw)
	}
	for _, k := range []string{"uiHash", "wsPaths", "setupMode", "adminOnly"} {
		if _, ok := keys[k]; ok {
			t.Errorf("camelCase key %q in %s", k, raw)
		}
	}
	var m commonv1.ServiceManifest
	if err := wire.Unmarshal(raw, &m); err != nil {
		t.Fatalf("wire.Unmarshal: %v", err)
	}
	return &m
}

func TestUIHealth_ServiceUnavailable_NoEmbed(t *testing.T) {
	mux := http.NewServeMux()
	registerUIRoutes(mux, fstest.MapFS{}, "v0.10.3", nil, nil, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/health", nil)
	mux.ServeHTTP(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("cache-control = %q, want no-cache", got)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("content-type = %q, want application/json", got)
	}
	m := assertManifestWire(t, rr.Body.Bytes(), false)
	if m.GetStatus() != "unavailable" || m.GetName() != "flow" || m.GetLabel() != "Workflows" || m.GetRoute() != "/flow" || m.GetDisplay() != "nav" || m.GetVersion() != "v0.10.3" || m.UiHash != nil {
		t.Errorf("manifest = %v", m)
	}
}

func TestUIHealth_OK_WhenRemoteEntryPresent(t *testing.T) {
	fsys := fstest.MapFS{
		"remoteEntry.js":    &fstest.MapFile{Data: []byte("/* MF entry */")},
		"assets/app-123.js": &fstest.MapFile{Data: []byte("console.log(1)")},
	}
	mux := http.NewServeMux()
	registerUIRoutes(mux, mustSub(t, fsys), "v0.10.4", nil, nil, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ui/health", nil)
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("cache-control = %q, want no-cache", got)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("content-type = %q, want application/json", got)
	}
	m := assertManifestWire(t, rr.Body.Bytes(), true)
	if m.GetStatus() != "ok" || m.GetName() != "flow" || m.GetLabel() != "Workflows" || m.GetRoute() != "/flow" || m.GetDisplay() != "nav" || m.GetVersion() != "v0.10.4" {
		t.Errorf("manifest = %v", m)
	}
	if len(m.GetUiHash()) != 16 {
		t.Errorf("ui_hash len = %d (%q), want 16 hex chars", len(m.GetUiHash()), m.GetUiHash())
	}

	mux2 := http.NewServeMux()
	fsys["assets/app-123.js"] = &fstest.MapFile{Data: []byte("console.log(2)")}
	registerUIRoutes(mux2, mustSub(t, fsys), "v0.10.4", nil, nil, nil)
	rr2 := httptest.NewRecorder()
	mux2.ServeHTTP(rr2, httptest.NewRequest(http.MethodGet, "/ui/health", nil))
	m2 := assertManifestWire(t, rr2.Body.Bytes(), true)
	if m2.GetUiHash() == "" || m2.GetUiHash() == m.GetUiHash() {
		t.Errorf("ui_hash should change on asset modification (%q vs %q)", m.GetUiHash(), m2.GetUiHash())
	}
}

func TestUI_RemoteEntryServed(t *testing.T) {
	fsys := fstest.MapFS{
		"remoteEntry.js": &fstest.MapFile{Data: []byte("ENTRYBODY")},
	}
	mux := http.NewServeMux()
	registerUIRoutes(mux, mustSub(t, fsys), "", nil, nil, nil)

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
	registerUIRoutes(mux, mustSub(t, fsys), "", nil, nil, nil)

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
	registerUIRoutes(mux, mustSub(t, fsys), "", nil, nil, nil)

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

func TestUIHealth_NotificationPath(t *testing.T) {
	for _, advertise := range []bool{false, true} {
		mux := http.NewServeMux()
		registerUIRoutes(mux, fstest.MapFS{}, "v1", func() bool { return advertise }, nil, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/ui/health", nil))
		raw := rr.Body.Bytes()
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatal(err)
		}
		if _, ok := keys["ws_paths"]; ok {
			t.Errorf("advertise=%v: ws_paths present: %s", advertise, raw)
		}
		path, ok := keys["notification_path"]
		if ok != advertise || (advertise && string(path) != `"/v1/notifications/subscribe"`) {
			t.Errorf("advertise=%v: notification_path = %s (body=%s)", advertise, path, raw)
		}
		if _, ok := keys["notificationPath"]; ok {
			t.Errorf("camelCase notificationPath in %s", raw)
		}
		m := assertManifestWire(t, raw, false)
		if m.GetNotificationPath() != map[bool]string{true: NotificationPath}[advertise] || len(m.GetWsPaths()) != 0 {
			t.Errorf("advertise=%v: manifest = %v", advertise, m)
		}
	}
}

// The shared policy API is listed only where it is served.
func TestUIHealth_SharedPolicyContract(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mgr, err := policy.NewManager(context.Background(), store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		authz *AuthzService
		want  string
	}{
		{"none", nil, ""},
		{"no manager", NewAuthzService(store, nil), ""},
		{"manager", NewAuthzService(store, mgr), "/v1/policy/shared"},
	} {
		mux := http.NewServeMux()
		registerUIRoutes(mux, fstest.MapFS{}, "v1", nil, c.authz, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/ui/health", nil))
		m := assertManifestWire(t, rr.Body.Bytes(), false)
		listed := slices.Contains(m.GetCapabilities(), "workfort.policy.v1")
		if slices.Contains(m.GetCapabilities(), "workfort.common.v1.delegation") != (c.authz != nil) {
			t.Errorf("%s: capabilities = %v", c.name, m.GetCapabilities())
		}
		if got := m.GetCapabilityBasePaths()["workfort.policy.v1"]; got != c.want || listed != (c.want != "") {
			t.Errorf("%s: manifest = %v", c.name, m)
		}
	}
}
