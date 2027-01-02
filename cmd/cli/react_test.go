// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const reactComments = `[{"id":"cmt_1","work_item_id":"wi_1","body":"a","sharkfin_notice":{"channel":"show","message_id":12}},
	{"id":"cmt_2","work_item_id":"wi_1","body":"b"},
	{"id":"cmt_3","work_item_id":"wi_1","body":"c","sharkfin_notice":{"channel":"show","error":"unavailable"}}]`

// sharkfinServer answers every reaction call and records "METHOD path token".
func sharkfinServer(t *testing.T, prefix string) (url string, requests *[]string) {
	t.Helper()
	requests = &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/forts/main/api/flow/v1/items/wi_1/comments" {
			_, _ = w.Write([]byte(reactComments))
			return
		}
		*requests = append(*requests, r.Method+" "+strings.TrimPrefix(r.URL.EscapedPath(), prefix)+" "+r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"message_id":"12","reactions":[{"emoji":"👍","count":2,"users":["kaz","flow-dev"]},{"emoji":":party:","count":1,"users":["kaz"],"custom_emoji_id":"cm_1"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, requests
}

func writeToken(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCLI_React(t *testing.T) {
	flow, tok, flowRequests := cliServer(t, map[string]string{"GET /v1/items/wi_1/comments": reactComments})
	sharkfin, requests := sharkfinServer(t, "")
	t.Setenv("SHARKFIN_URL", sharkfin)
	t.Setenv("SHARKFIN_TOKEN_FILE", writeToken(t, "sfk_mine"))

	const path = "/api/v1/messages/12/reactions"
	for _, c := range []struct {
		args []string
		want string // the call to Sharkfin; empty: none, and the command fails
		out  string
	}{
		{[]string{"cmt_1"}, "PUT " + path + "/%F0%9F%91%8D", "👍 2 (kaz, flow-dev)"},
		{[]string{"cmt_1", "🎉", "--remove"}, "DELETE " + path + "/%F0%9F%8E%89", ":party: 1 (kaz) cm_1"},
		{[]string{"cmt_1", "--custom-emoji", "cm/1"}, "PUT " + path + "/custom/cm%2F1", "👍 2"},
		{[]string{"cmt_1", "--list"}, "GET " + path, "👍 2"},
		{[]string{"cmt_1", "--list", "--json"}, "GET " + path, `"custom_emoji_id": "cm_1"`},
		{[]string{"cmt_1", "🎉", "--list"}, "", "--list takes no emoji"},
		{[]string{"cmt_1", "🎉", "--custom-emoji", "cm_1"}, "", "not both"},
		{[]string{"cmt_2"}, "", "no Sharkfin message"},
		{[]string{"cmt_3"}, "", "no Sharkfin message"},
		{[]string{"cmt_9"}, "", "no comment cmt_9"},
	} {
		*requests = nil
		out, _, err := runCLI(t, flow, tok, append([]string{"items", "react", "wi_1"}, c.args...)...)
		var want []string
		if c.want != "" {
			want = []string{c.want + " Bearer sfk_mine"}
		} else if err != nil {
			out = err.Error()
		}
		if (err == nil) != (c.want != "") || !slices.Equal(*requests, want) || !strings.Contains(out, c.out) {
			t.Errorf("react %v: calls %q, want %q; output %q, want %q; err %v", c.args, *requests, want, out, c.out, err)
		}
	}
	for _, r := range *flowRequests {
		if strings.Contains(r, "reactions") {
			t.Errorf("Flow was asked for reactions: %s", r)
		}
	}

	out, _, err := runCLI(t, flow, tok, "items", "comments", "wi_1")
	if err != nil || !strings.Contains(out, "(Sharkfin: #show, message 12)") || strings.Count(out, "Sharkfin:") != 1 {
		t.Errorf("comments = %q, %v", out, err)
	}
}

// Behind a gateway the Flow sign-in works for Sharkfin too. A Flow API key does
// not, and never leaves for another service.
func TestCLI_ReactBehindGateway(t *testing.T) {
	for _, tc := range []struct{ name, flowToken, sharkfinToken, want string }{
		{"the Flow sign-in", "jwt.of.kaz", "", "Bearer jwt.of.kaz"},
		{"a Sharkfin sign-in first", "jwt.of.kaz", "sfk_mine", "Bearer sfk_mine"},
		{"a Flow API key", "flk_x", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url, requests := sharkfinServer(t, "/forts/main/api/sharkfin")
			if tc.sharkfinToken != "" {
				t.Setenv("SHARKFIN_TOKEN_FILE", writeToken(t, tc.sharkfinToken))
			}
			_, _, err := runCLI(t, url+"/forts/main/api/flow", writeToken(t, tc.flowToken), "items", "react", "wi_1", "cmt_1", "--list")
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "no Sharkfin sign-in") || len(*requests) != 0 {
					t.Fatalf("calls %q, err %v", *requests, err)
				}
				return
			}
			if want := []string{"GET /api/v1/messages/12/reactions " + tc.want}; err != nil || !slices.Equal(*requests, want) {
				t.Fatalf("calls %q, want %q; err %v", *requests, want, err)
			}
		})
	}
	// Without a gateway there is no guessing where Sharkfin is.
	flow, tok, _ := cliServer(t, map[string]string{"GET /v1/items/wi_1/comments": reactComments})
	if _, _, err := runCLI(t, flow, tok, "items", "react", "wi_1", "cmt_1"); err == nil || !strings.Contains(err.Error(), "SHARKFIN_URL") {
		t.Fatalf("no address: %v", err)
	}
}
