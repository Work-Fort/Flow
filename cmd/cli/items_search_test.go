// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// flow items search reads the Proto form, with items left out when there are
// none, and the form older Flow daemons send.
func TestCLI_ItemsSearch(t *testing.T) {
	const row = `{"id":"wi_1","title":"Add types","instance_id":"ins_1","instance_name":"sdlc","current_step_id":"stp_1",` +
		`"status":"In progress","is_terminal":false,"assigned_agent_id":"agt_1","priority":"high","url":"/flow/work-items/wi_1",` +
		`"updated_at":"2026-12-21T20:57:44.112368558Z"`
	for name, tc := range map[string]struct{ body, want string }{
		"no items":            {`{"total":0}`, "0 of 0 items"},
		"no items, old form":  {`{"$schema":"http://flow/schemas/x.json","items":[],"total":0}`, "0 of 0 items"},
		"past the last item":  {`{"total":40}`, "0 of 40 items"},
		"one of many":         {`{"items":[` + row + `}],"total":40}`, "1 of 40 items"},
		"old form of the row": {`{"items":[` + row + `,"action_kind":"","pr":{"forge":"github","number":17}}],"total":1}`, "1 of 1 items"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/items" || r.URL.Query().Get("q") != "types" {
					t.Errorf("request %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			tokFile := filepath.Join(t.TempDir(), "tok")
			if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) string {
				t.Helper()
				var out bytes.Buffer
				root := newTestRoot(t, srv.URL, tokFile)
				root.SetOut(&out)
				root.SetArgs(append([]string{"items", "search", "--q", "types"}, args...))
				if err := root.Execute(); err != nil {
					t.Fatal(err)
				}
				return out.String()
			}
			out := run()
			if !strings.Contains(out, tc.want) {
				t.Errorf("output = %q, want %q", out, tc.want)
			}
			if strings.Contains(tc.body, "wi_1") {
				for _, cell := range []string{"wi_1", "high", "In progress", "agt_1", "sdlc", "Add types"} {
					if !strings.Contains(out, cell) {
						t.Errorf("output %q lacks %q", out, cell)
					}
				}
			}
			if out := run("--json"); !strings.Contains(out, `"total"`) {
				t.Errorf("--json = %q", out)
			}
		})
	}
}

func TestItemsSearch_SubjectFlags(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write([]byte(`{"total":0}`))
	}))
	defer srv.Close()
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := newTestRoot(t, srv.URL, tokFile)
	root.SetOut(&bytes.Buffer{})
	root.SetArgs([]string{"items", "search", "--subject-kind", "release", "--subject-action", "app_id:a,b", "--subject-action", "url:https://x", "--include", "subject"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	want := url.Values{"subject_kind": {"release"}, "subject_action": {"app_id:a,b", "url:https://x"}, "include": {"subject"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("query = %v, want %v", got, want)
	}
}
