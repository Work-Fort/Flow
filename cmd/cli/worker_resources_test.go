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

func TestCLI_WorkerResources(t *testing.T) {
	last := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = strings.TrimSpace(r.Method + " " + r.URL.RequestURI() + " " + string(body))
		const shared = `{"kind":"drive","name":"a-state","owners":[{"kind":"instance","id":"ins_a"},{"kind":"project","id":"prj_b"}],"updated_by":"kaz"}`
		switch {
		case strings.HasSuffix(r.URL.Path, "/check"):
			_, _ = io.WriteString(w, `{"refused":[{"instance_id":"ins_c","instance_name":"c","kind":"share","name":"media","source":"config"},{"instance_id":"ins_f","instance_name":"f","kind":"share","name":"y","source":"candidate y:m","reason":"no team"}],`+
				`"implicit":[{"instance_id":"ins_e","instance_name":"e","kind":"share","name":"auth/x","source":"candidate x:m"}],"shared":[`+shared+
				`],"unowned":[{"kind":"drive","name":"old","owners":[]}],"unchecked":[{"instance_id":"ins_d","reason":"no answer"}]}`)
		case r.Method == http.MethodPut:
			_, _ = io.WriteString(w, shared)
		default:
			_, _ = io.WriteString(w, `[`+shared+`]`)
		}
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args, request string
		out           []string
	}{
		{"list", "GET /v1/worker-resources", []string{"drive:a-state", "instance:ins_a, project:prj_b", "kaz"}},
		{"list --kind drive", "GET /v1/worker-resources?kind=drive", nil},
		{"set share:auth/* --owner instance:sdlc --owner project:prj_b", `PUT /v1/worker-resources {"kind":"share","name":"auth/*","owners":[{"kind":"instance","id":"sdlc"},{"kind":"project","id":"prj_b"}]}`, []string{"drive:a-state"}},
		{"set drive:a --no-owner", `PUT /v1/worker-resources {"kind":"drive","name":"a","owners":[]}`, nil},
		{"check", "GET /v1/worker-resources/check", []string{"refused", "share:media", "ins_c (c), from config", "shared", "unowned", "drive:old", "ins_d: no answer", "ins_f (f), from candidate y:m: no team", "2 refused, 1 shared, 1 unowned, 1 unchecked, 1 implicit", "implicit (profile)", "share:auth/x", "ins_e (e), from candidate x:m"}},
		{"check --json", "GET /v1/worker-resources/check", []string{`"unowned"`}},
	} {
		out, _, err := runCLI(t, srv.URL, tok, append([]string{"worker-resources"}, strings.Fields(tc.args)...)...)
		if err != nil || last != tc.request {
			t.Errorf("%s: request %q, want %q (err %v)", tc.args, last, tc.request, err)
		}
		for _, want := range tc.out {
			if !strings.Contains(out, want) {
				t.Errorf("%s: output lacks %q:\n%s", tc.args, want, out)
			}
		}
	}
	last = ""
	for _, args := range []string{"set drive:a", "set drive:a --owner ins_a", "set drive:a --owner team:x", "set drive:a --owner instance:", "set a --no-owner", "set disk:a --no-owner", "set drive:a --no-owner --owner instance:x",
		"check -- --hive-url x", "check --dry-run x", "check --dry-run x -- --hive-url y"} {
		if _, _, err := runCLI(t, srv.URL, tok, append([]string{"worker-resources"}, strings.Fields(args)...)...); err == nil || last != "" {
			t.Errorf("%s: err = %v, request = %q", args, err, last)
		}
	}
}
