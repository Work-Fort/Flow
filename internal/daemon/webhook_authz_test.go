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
		{"project": "*", "principals": ["sharkfin", "both"], "capabilities": ["webhook:receive:sharkfin"]},
		{"id": "old-rule", "project": "*", "principals": ["plain", "both"], "capabilities": ["webhook:receive"]},
		{"project": "*", "principals": ["combine"], "capabilities": ["webhook:receive:combine"]},
		{"project": "*", "principals": ["all"], "capabilities": ["*"]}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A policy that names the deprecated capability loads, with one warning.
	pol, err := policy.NewReloader(t.Context(), path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); strings.Count(got, "deprecated capability") != 1 || !strings.Contains(got, "old-rule") {
		t.Errorf("want one warning about old-rule, got: %s", got)
	}

	authz := NewAuthzService(nil, pol)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	sharkfin := withWebhookAuthz(authz, policy.CapWebhookReceiveSharkfin, ok)
	combine := withWebhookAuthz(authz, policy.CapWebhookReceiveCombine, ok)

	for _, c := range []struct {
		caller            string
		sharkfin, combine int
	}{
		{"sharkfin", http.StatusNoContent, http.StatusForbidden},
		{"both", http.StatusNoContent, http.StatusForbidden},
		{"plain", http.StatusForbidden, http.StatusForbidden},
		{"combine", http.StatusForbidden, http.StatusNoContent},
		{"all", http.StatusNoContent, http.StatusNoContent},
		{"nobody", http.StatusForbidden, http.StatusForbidden},
		{"", http.StatusForbidden, http.StatusForbidden}, // not signed in
	} {
		for _, route := range []struct {
			name string
			h    http.Handler
			want int
		}{{"sharkfin", sharkfin, c.sharkfin}, {"combine", combine, c.combine}} {
			r := httptest.NewRequest(http.MethodPost, "/hook", nil)
			if c.caller != "" {
				r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Username: c.caller}))
			}
			w := httptest.NewRecorder()
			route.h.ServeHTTP(w, r)
			if w.Code != route.want {
				t.Errorf("%q on %s: status = %d, want %d", c.caller, route.name, w.Code, route.want)
			}
		}
	}
}
