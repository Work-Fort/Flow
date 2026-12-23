// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/policy"
)

func TestWebhookAuthz(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	path := filepath.Join(t.TempDir(), "policy.hujson")
	if err := os.WriteFile(path, []byte(`{"flow": [
		{"project": "*", "principals": ["new", "both"], "capabilities": ["webhook:receive:sharkfin"]},
		{"project": "*", "principals": ["old", "old2", "both"], "capabilities": ["webhook:receive"]},
		{"project": "*", "principals": ["other"], "capabilities": ["webhook:receive:combine"]},
		{"project": "*", "principals": ["all"], "capabilities": ["*"]}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(t.Context(), path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	authz := NewAuthzService(nil, pol)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	withLegacy := withWebhookAuthz(authz, policy.CapWebhookReceiveSharkfin, policy.CapWebhookReceive, ok)
	strict := withWebhookAuthz(authz, policy.CapWebhookReceiveCombine, "", ok)

	for _, c := range []struct {
		caller                   string
		legacyRoute, strictRoute int
		warnings                 int
	}{
		{"new", http.StatusNoContent, http.StatusForbidden, 0},
		{"both", http.StatusNoContent, http.StatusForbidden, 0},
		{"old", http.StatusNoContent, http.StatusForbidden, 1},
		{"old2", http.StatusNoContent, http.StatusForbidden, 1},
		{"other", http.StatusForbidden, http.StatusNoContent, 0},
		{"all", http.StatusNoContent, http.StatusNoContent, 0},
		{"nobody", http.StatusForbidden, http.StatusForbidden, 0},
		{"", http.StatusForbidden, http.StatusForbidden, 0}, // not signed in
	} {
		logs.Reset()
		for range 2 {
			for _, route := range []struct {
				h    http.Handler
				want int
			}{{withLegacy, c.legacyRoute}, {strict, c.strictRoute}} {
				r := httptest.NewRequest(http.MethodPost, "/hook", nil)
				if c.caller != "" {
					r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Username: c.caller}))
				}
				w := httptest.NewRecorder()
				route.h.ServeHTTP(w, r)
				if w.Code != route.want {
					t.Errorf("%q: status = %d, want %d", c.caller, w.Code, route.want)
				}
			}
		}
		if got := strings.Count(logs.String(), "deprecated capability"); got != c.warnings {
			t.Errorf("%q: %d warnings, want %d: %s", c.caller, got, c.warnings, logs.String())
		}
	}
}
