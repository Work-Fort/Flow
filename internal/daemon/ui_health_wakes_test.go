// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestUIHealth_PendingAgentWakes(t *testing.T) {
	var n int
	var fail error
	mux := http.NewServeMux()
	registerUIRoutes(mux, fstest.MapFS{"remoteEntry.js": &fstest.MapFile{Data: []byte("x")}}, "v1", false, nil,
		func(context.Context) (int, error) { return n, fail })
	metadata := func() map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ui/health", nil))
		var m struct {
			Name     string         `json:"name"`
			Status   string         `json:"status"`
			Metadata map[string]any `json:"metadata"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Code != http.StatusOK || m.Name != "flow" || m.Status != "ok" || m.Metadata["capabilities"] == nil {
			t.Fatalf("/ui/health = %d %s (%v)", w.Code, w.Body, err)
		}
		return m.Metadata
	}
	for _, n = range []int{0, 3} {
		if got := metadata()["pending_agent_wakes"]; got != float64(n) {
			t.Errorf("pending_agent_wakes = %v, want %d", got, n)
		}
	}
	fail = errors.New("database down")
	if got, ok := metadata()["pending_agent_wakes"]; ok {
		t.Errorf("pending_agent_wakes = %v without a database", got)
	}
}
