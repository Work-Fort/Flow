// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI_ItemsTags(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = r.URL.RequestURI() + " " + string(body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/items") && r.Method == http.MethodGet && r.URL.Path != "/v1/items":
			_, _ = io.WriteString(w, `[{"id":"wi_1","title":"t","tags":["docs","ga"]}]`)
		case r.URL.Path == "/v1/instances/ins":
			_, _ = io.WriteString(w, `{"id":"ins","tag_counts":[{"tag":"docs","count":2},{"tag":"ga","count":1}]}`)
		case r.URL.Path == "/v1/items":
			_, _ = io.WriteString(w, `{"items":[{"id":"wi_1","title":"t","tags":["docs","ga"]}],"total":1}`)
		default:
			_, _ = io.WriteString(w, `{"id":"wi_1","tags":["docs","ga"],"total":0}`)
		}
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ args, sent, prints string }{
		{"items create ins --title t --tag docs --tag ga,bug", `/v1/instances/ins/items {"priority":"normal","tags":["docs","ga","bug"],"title":"t"}`, ""},
		{"items update wi_1 --tag docs --untag ga", `/v1/items/wi_1 {"add_tags":["docs"],"remove_tags":["ga"]}`, ""},
		{"items update wi_1 --set-tags docs,ga", `/v1/items/wi_1 {"tags":["docs","ga"]}`, ""},
		{"items update wi_1 --set-tags=", `/v1/items/wi_1 {"tags":[]}`, ""},
		{"items list ins --tag docs --tag ga", `/v1/instances/ins/items?tag=docs&tag=ga `, "docs,ga"},
		{"items search --tag docs,ga", `/v1/items?tag=docs%2Cga `, "docs,ga"},
		{"items get wi_1", `/v1/items/wi_1 `, "docs, ga"},
		{"items get wi_1 --json", `/v1/items/wi_1 `, `"tags"`},
		{"instances get ins", `/v1/instances/ins `, "docs (2), ga (1)"},
	} {
		out, _, err := runCLI(t, srv.URL, tok, strings.Fields(tc.args)...)
		if err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if strings.TrimSpace(got) != strings.TrimSpace(tc.sent) || !strings.Contains(out, tc.prints) {
			t.Errorf("%s: sent %s, want %s; printed\n%s", tc.args, got, tc.sent, out)
		}
	}
	if _, _, err := runCLI(t, srv.URL, tok, "items", "update", "wi_1", "--set-tags", "a", "--tag", "b"); err == nil {
		t.Error("--set-tags with --tag is accepted")
	}
}
