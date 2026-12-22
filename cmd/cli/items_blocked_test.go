// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newBlockedTestServer(t *testing.T, body string) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv, tok
}

func TestCLI_ItemsGetBlockedBy(t *testing.T) {
	srv, tok := newBlockedTestServer(t, `{"id":"wi_1","blocked_by":["wi_2","wi_3"]}`)
	out, _, err := runCLI(t, srv.URL, tok, "items", "get", "wi_1")
	if err != nil || !strings.Contains(out, "BLOCKED_BY") || !strings.Contains(out, "wi_2, wi_3") {
		t.Fatalf("output %q err=%v", out, err)
	}
	out, _, err = runCLI(t, srv.URL, tok, "items", "get", "wi_1", "--json")
	var got struct {
		BlockedBy []string `json:"blocked_by"`
	}
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || len(got.BlockedBy) != 2 {
		t.Fatalf("json output %q err=%v", out, err)
	}

	srv, tok = newBlockedTestServer(t, `{"id":"wi_1","blocked_by":[]}`)
	if out, _, err = runCLI(t, srv.URL, tok, "items", "get", "wi_1"); err != nil || strings.Contains(out, "BLOCKED_BY") {
		t.Fatalf("output %q err=%v", out, err)
	}
}

func TestCLI_ItemsWorkerInspectBlockers(t *testing.T) {
	srv, tok := newBlockedTestServer(t, `{"work_item_id":"wi_1","state":"not_spawned","waiting_for_blockers":["wi_2","wi_3"]}`)
	out, _, err := runCLI(t, srv.URL, tok, "items", "worker", "inspect", "wi_1")
	if err != nil || !strings.Contains(out, "waiting for blockers: wi_2, wi_3") {
		t.Fatalf("output %q err=%v", out, err)
	}
}

// Warnings go to stderr, so that --json output stays parseable.
func TestCLI_ItemsWarnings(t *testing.T) {
	srv, tok := newBlockedTestServer(t, `{"id":"wi_1","warnings":["Flow ignores fields.depends_on; link it"]}`)
	for _, args := range [][]string{
		{"items", "create", "ins", "--title", "t", "--fields", `{"depends_on":"wi_2"}`},
		{"items", "update", "wi_1", "--fields-patch", `{"depends_on":"wi_2"}`},
	} {
		for _, args := range [][]string{args, append(args, "--json")} {
			out, stderr, err := runCLI(t, srv.URL, tok, args...)
			if err != nil || stderr != "warning: Flow ignores fields.depends_on; link it\n" || strings.HasPrefix(out, "warning") {
				t.Errorf("%v: stdout %q stderr %q err=%v", args, out, stderr, err)
			}
		}
	}
}

func TestCLI_ItemsLinkHelp(t *testing.T) {
	for _, args := range [][]string{{"items", "--help"}, {"items", "link", "--help"}} {
		out, _, err := runCLI(t, "http://127.0.0.1:0", "", args...)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"--adapter flow --type blocked_by|blocks|related", "--external-id <wi_id>",
			"flow items link wi_1 --adapter flow --type blocked_by --external-id wi_2"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: no %q in\n%s", args, want, out)
			}
		}
	}
}
