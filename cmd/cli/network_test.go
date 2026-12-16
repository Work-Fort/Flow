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

func TestCLI_Network(t *testing.T) {
	last := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = strings.TrimSpace(r.Method + " " + r.URL.Path + " " + string(body))
		_, _ = io.WriteString(w, `{"http_proxy":"http://proxy:1","http_proxy_has_credentials":true,"https_proxy":"","https_proxy_has_credentials":false,"no_proxy":"a","ca_bundle":"-----BEGIN CERTIFICATE-----\n"}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tok, proxy, ca, empty := file("tok", "flk_x"), file("proxy", "http://u:zzsecret@proxy:1\n"), file("ca", "pem\n"), file("empty", "\n")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"get"}, `GET /v1/agent-network`},
		{[]string{"set", "--http-proxy-file", proxy, "--https-proxy-file", proxy, "--no-proxy", "a", "--ca-bundle-file", ca},
			`PUT /v1/agent-network {"ca_bundle":"pem","http_proxy":"http://u:zzsecret@proxy:1","https_proxy":"http://u:zzsecret@proxy:1","no_proxy":"a"}`},
		{[]string{"set", "--clear"}, `PUT /v1/agent-network {}`},
	} {
		out, errOut, err := runCLI(t, srv.URL, tok, append([]string{"network"}, tc.args...)...)
		if err != nil || last != tc.want {
			t.Errorf("%v: request %q, want %q (err %v)", tc.args, last, tc.want, err)
		}
		if !strings.Contains(out, "http://proxy:1 (with user name and password)") || !strings.Contains(out, "1 extra certificate") || strings.Contains(out+errOut, "zzsecret") {
			t.Errorf("%v: output %q %q", tc.args, out, errOut)
		}
	}
	last = ""
	for _, args := range [][]string{
		{"set"},
		{"set", "--clear", "--no-proxy", "a"},
		{"set", "--http-proxy-file", empty},
		{"set", "--http-proxy-file", "-", "--ca-bundle-file", "-"},
	} {
		if _, _, err := runCLI(t, srv.URL, tok, append([]string{"network"}, args...)...); err == nil || last != "" {
			t.Errorf("%v: err = %v, request = %q", args, err, last)
		}
	}
}
