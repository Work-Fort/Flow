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

func TestCLI_ItemsDependsOn(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := `{"id":"wi_1"}`
		switch {
		case r.Method != http.MethodGet:
			got = nil
			_ = json.NewDecoder(r.Body).Decode(&got)
		case r.URL.Path == "/v1/items/wi_1":
			body = `{"id":"wi_1","external_links":[
				{"adapter":"flow","service_type":"blocked_by","external_id":"wi_2"},
				{"adapter":"flow","service_type":"blocked_by","external_id":"wi_3"},
				{"adapter":"flow","service_type":"blocks","external_id":"wi_4"}]}`
		case r.URL.Path == "/v1/items/wi_2":
			body = `{"id":"wi_2","title":"First","current_step_id":"stp_a"}`
		default:
			w.WriteHeader(http.StatusForbidden)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"create", "ins", "--title", "t", "--depends-on", "wi_2, wi_3", "--depends-on", "wi_4"},
			`{"depends_on":["wi_2","wi_3","wi_4"],"priority":"normal","title":"t"}`},
		{[]string{"update", "wi_1", "--depends-on", "wi_2", "--no-depends-on", "wi_3,wi_4"},
			`{"depends_on":["wi_2"],"remove_depends_on":["wi_3","wi_4"]}`},
	} {
		if _, _, err := runCLI(t, srv.URL, tok, append([]string{"items"}, tc.args...)...); err != nil {
			t.Fatal(err)
		}
		if body, _ := json.Marshal(got); string(body) != tc.want {
			t.Errorf("%v sent %s, want %s", tc.args, body, tc.want)
		}
	}
	out, _, err := runCLI(t, srv.URL, tok, "items", "get", "wi_1")
	if err != nil || !strings.Contains(out, "\nDepends on: wi_2 (First, stp_a)\nDepends on: wi_3\n") || strings.Contains(out, "on: wi_4") {
		t.Errorf("get = %q, %v", out, err)
	}
}
