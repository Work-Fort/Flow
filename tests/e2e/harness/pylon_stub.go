// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"encoding/json"
	"net"
	"net/http"
)

// PylonService is the JSON shape the Pylon client expects per service.
// Field names match pylon/lead/client/go/types.go on the wire.
type PylonService struct {
	Name      string   `json:"name"`
	Label     string   `json:"label"`
	Route     string   `json:"route"`
	BaseURL   string   `json:"base_url"`
	UI        bool     `json:"ui"`
	Connected bool     `json:"connected"`
	WSPaths   []string `json:"ws_paths"`
}

// CeremonyOrigin is the one ceremony origin that the Pylon stub has.
var CeremonyOrigin = map[string]any{"id": "keys", "origin": "https://keys.fort.example", "rp_id": "keys.fort.example", "revision": "7"}

// StartPylonStub serves GET /api/services with the provided service list, and
// GET /api/catalog-sources with the catalogs.
// The list is captured at start time; tests that need to vary the
// registry must restart the stub.
func StartPylonStub(services []PylonService, catalogs ...*CatalogStub) (addr string, stop func()) {
	body, _ := json.Marshal(map[string]any{"services": services, "ceremony_origins": []any{CeremonyOrigin}})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/services", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	})

	mux.HandleFunc("GET /api/catalog-sources", func(w http.ResponseWriter, _ *http.Request) {
		list := []any{}
		for _, c := range catalogs {
			list = append(list, c.sources()...)
		}
		writeJSON(w, http.StatusOK, map[string]any{"catalog_sources": list})
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("pylon_stub: listen: " + err.Error())
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)

	return ln.Addr().String(), func() { srv.Close() }
}
