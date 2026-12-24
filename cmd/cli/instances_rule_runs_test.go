// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI_InstancesRuleRuns(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.RequestURI()
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "run_1", "rule_key": "nap", "event_id": "ev", "status": "succeeded",
			"warnings": []string{"not posted: HTTP 429", "x"}, "item_ids": []string{"wi_1"}}})
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ args, request, out string }{
		{"list naps --limit 5", "GET /v1/instances/naps/rule-runs?limit=5", "2 warning(s): not posted: HTTP 429"},
		{"retry naps run_1", "POST /v1/instances/naps/rule-runs/run_1/retry", "retrying run_1"},
	} {
		var out bytes.Buffer
		root := newTestRoot(t, srv.URL, tok)
		root.SetOut(&out)
		root.SetArgs(append([]string{"instances", "rule-runs"}, strings.Fields(tc.args)...))
		if err := root.Execute(); err != nil || got != tc.request || !strings.Contains(out.String(), tc.out) {
			t.Errorf("%s: err %v, request %q, output %q", tc.args, err, got, out.String())
		}
	}
}
