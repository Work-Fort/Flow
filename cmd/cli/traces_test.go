// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI_ItemsTracesExportsPagesAsJSONL(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RequestURI())
		if r.URL.Path != "/v1/items/wi_1/traces" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("page_token") == "" {
			_, _ = w.Write([]byte(`{"events":[{"version":1,"attempt_id":"a1","seq":"1","assistant_text":{"text":"one"}}],"next_page_token":"1","complete":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"events":[{"version":1,"attempt_id":"a1","seq":"2","end":{"status":"WORKER_TRACE_END_STATUS_COMPLETE"}}],"complete":true}`))
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errOut, err := runCLI(t, srv.URL, tok, "items", "traces", "wi_1", "--attempt", "a1", "--export", "jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"text":"one"`) || !strings.Contains(lines[1], "WORKER_TRACE_END_STATUS_COMPLETE") || errOut != "" {
		t.Fatalf("out=%q err=%q", out, errOut)
	}
	if len(seen) != 2 || !strings.Contains(seen[0], "attempt_id=a1") || !strings.Contains(seen[1], "page_token=1") {
		t.Fatalf("requests = %v", seen)
	}
	if _, _, err := runCLI(t, srv.URL, tok, "items", "traces", "wi_1"); err == nil {
		t.Fatal("exporting without --export succeeded")
	}
}
