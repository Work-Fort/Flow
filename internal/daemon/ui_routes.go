// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"strings"
)

// uiManifest is the JSON envelope the Scope shell decodes from
// /ui/health. Mirrors the Sharkfin/Hive shape so Scope handles
// discovery and ui_hash auto-refresh with one code path.
type uiManifest struct {
	Status  string   `json:"status"`
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Route   string   `json:"route"`
	Display string   `json:"display,omitempty"`
	Version string   `json:"version,omitempty"`
	UIHash  string   `json:"ui_hash,omitempty"`
	WSPaths []string `json:"ws_paths"`
}

const (
	uiName    = "flow"
	uiLabel   = "Flow"
	uiRoute   = "/flow"
	uiDisplay = "nav"
)

// registerUIRoutes mounts /ui/health and the static file server at
// /ui/* against fsys. fsys must be rooted at the Vite output dir
// (the caller passes fs.Sub(web.Dist, "dist") for the embedded
// case, or a testing fs in tests). When fsys has no remoteEntry.js,
// /ui/health returns 503 — Scope's ServiceTracker treats that as
// "service reachable, UI not built".
func registerUIRoutes(mux *http.ServeMux, fsys fs.FS, version string) {
	hasRemoteEntry := fileExists(fsys, "remoteEntry.js")
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = "dev"
	}
	var uiHash string
	if hasRemoteEntry {
		uiHash = computeUIHash(fsys)
	}

	mux.HandleFunc("GET /ui/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		m := uiManifest{
			Name:    uiName,
			Label:   uiLabel,
			Route:   uiRoute,
			Display: uiDisplay,
			Version: ver,
			UIHash:  uiHash,
			WSPaths: []string{},
		}
		if hasRemoteEntry {
			m.Status = "ok"
			w.WriteHeader(http.StatusOK)
		} else {
			m.Status = "unavailable"
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(m)
	})

	fileServer := http.StripPrefix("/ui/", http.FileServer(http.FS(fsys)))
	mux.Handle("/ui/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/ui/")
		if strings.HasPrefix(path, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		// Probe whether the file exists before delegating to the file server.
		// Unknown paths (SPA client-side routes) fall back to index.html so
		// that browser refreshes on deep-links work correctly.
		if path != "" && path != "index.html" && !strings.HasPrefix(path, "assets/") {
			if _, err := fs.Stat(fsys, path); err != nil {
				http.ServeFileFS(w, r, fsys, "index.html")
				return
			}
		}
		fileServer.ServeHTTP(w, r)
	}))
}

func computeUIHash(fsys fs.FS) string {
	h := sha256.New()
	hasFiles := false
	_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		f, oErr := fsys.Open(path)
		if oErr != nil {
			return nil
		}
		defer f.Close()
		hasFiles = true
		_, _ = io.WriteString(h, path)
		_, _ = h.Write([]byte{0})
		_, _ = io.Copy(h, f)
		_, _ = h.Write([]byte{0})
		return nil
	})
	if !hasFiles {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func fileExists(fsys fs.FS, name string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
