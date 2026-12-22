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

// flow items transition sends the report from --report, --report-file or,
// without either, the file FLOW_REPORT_FILE names. A missing or empty file is
// skipped with a warning; one over 16 KiB is refused before any request.
func TestCLI_ItemsTransitionReport(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	envFile := write("env.md", "from env\n")
	flagFile := write("flag.md", "from flag file\n")
	empty := write("empty.md", "  \n")
	big := write("big.md", strings.Repeat("x", 16<<10+1))
	for name, tc := range map[string]struct {
		env      string
		args     []string
		want     string // report sent; "" means no report key
		warn     bool
		wantErr  string
		noSubmit bool
	}{
		"env file":           {env: envFile, want: "from env\n"},
		"flag wins over env": {env: envFile, args: []string{"--report", "from flag"}, want: "from flag"},
		"file wins over env": {env: envFile, args: []string{"--report-file", flagFile}, want: "from flag file\n"},
		"missing env file":   {env: filepath.Join(dir, "nope.md"), warn: true},
		"empty env file":     {env: empty, warn: true},
		"no env":             {},
		"env file too big":   {env: big, wantErr: "at most 16 KiB", noSubmit: true},
	} {
		t.Run(name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/items/wi_1/transition" {
					t.Errorf("request %s", r.URL)
				}
				_ = json.NewDecoder(r.Body).Decode(&got)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"wi_1","current_step_id":"stp_2"}`))
			}))
			defer srv.Close()
			tokFile := filepath.Join(t.TempDir(), "tok")
			if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			root := newTestRoot(t, srv.URL, tokFile)
			t.Setenv("FLOW_REPORT_FILE", tc.env)
			var out, errOut bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&errOut)
			root.SetArgs(append([]string{"items", "transition", "wi_1", "--transition", "trn_1"}, tc.args...))
			err := root.Execute()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.noSubmit {
				if got != nil {
					t.Fatalf("transition sent: %v", got)
				}
				return
			}
			report, has := got["report"]
			if tc.want == "" && has {
				t.Errorf("report sent: %q", report)
			}
			if tc.want != "" && report != tc.want {
				t.Errorf("report = %q, want %q", report, tc.want)
			}
			if w := strings.Contains(errOut.String(), "warning: FLOW_REPORT_FILE"); w != tc.warn {
				t.Errorf("warning = %v, stderr %q", w, errOut.String())
			}
		})
	}
}
