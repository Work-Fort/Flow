// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// cliServer answers each "METHOD URI" with a status and body, everything else
// with 404, and records the requests with their bodies.
func cliServer(t *testing.T, answers map[string]string) (url, tok string, requests *[]string) {
	t.Helper()
	requests = &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := r.Method + " " + r.URL.RequestURI()
		*requests = append(*requests, strings.TrimSpace(req+" "+string(body)))
		answer, ok := answers[req]
		switch {
		case !ok:
			http.Error(w, `{"detail":"not found"}`, http.StatusNotFound)
		case answer == "":
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(answer, "403"):
			http.Error(w, `{"detail":"permission denied"}`, http.StatusForbidden)
		default:
			_, _ = io.WriteString(w, answer)
		}
	}))
	t.Cleanup(srv.Close)
	tok = filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("flk_x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return srv.URL, tok, requests
}

type cliCase struct {
	args     []string
	requests []string
	// out is what the output has, or, if fails, the error.
	out   []string
	fails bool
}

func runCases(t *testing.T, url, tok string, requests *[]string, cases []cliCase) {
	t.Helper()
	for _, c := range cases {
		*requests = nil
		out, _, err := runCLI(t, url, tok, c.args...)
		if (err != nil) != c.fails || !slices.Equal(*requests, c.requests) {
			t.Errorf("%v: requests %q, want %q (err %v)", c.args, *requests, c.requests, err)
			continue
		}
		if c.fails {
			out = err.Error()
		} else if slices.Contains(c.args, "--json") && !json.Valid([]byte(out)) {
			t.Errorf("%v: not JSON: %q", c.args, out)
		}
		for _, want := range c.out {
			if !strings.Contains(out, want) {
				t.Errorf("%v: %q lacks %q", c.args, out, want)
			}
		}
	}
}

func TestCLI_Bots(t *testing.T) {
	const bot = `{"id":"bot_1","project_id":"prj_1","api_key_id":"flk_id1","hive_role_assignments":["developer"],"created_at":"2026-12-30T08:00:00Z","updated_at":"2026-12-30T08:00:00Z"}`
	const path = "/v1/projects/web/bot"
	url, tok, requests := cliServer(t, map[string]string{
		"GET /v1/projects":               `[{"id":"prj_1","key":"web"},{"id":"prj_2","key":"none"}]`,
		"GET /v1/projects/prj_1/bot":     bot,
		"GET " + path:                    bot,
		"POST " + path:                   `{"bot":` + bot + `,"plaintext_api_key":"flk_new"}`,
		"POST " + path + "/rotate-key":   `{"bot":` + bot + `,"plaintext_api_key":"flk_rotated"}`,
		"DELETE " + path:                 "",
		"POST /v1/projects/locked/bot":   "403",
		"DELETE /v1/projects/locked/bot": "403",
	})
	key := filepath.Join(t.TempDir(), "key")
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(key, []byte("flk_mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := []string{"GET /v1/projects", "GET /v1/projects/prj_1/bot", "GET /v1/projects/prj_2/bot"}
	runCases(t, url, tok, requests, []cliCase{
		{args: []string{"bots", "list"}, requests: list, out: []string{"web", "bot_1", "flk_id1", "developer"}},
		{args: []string{"bots", "list", "--json"}, requests: list, out: []string{`"api_key_id": "flk_id1"`}},
		{args: []string{"bots", "get", "web"}, requests: []string{"GET " + path}, out: []string{"bot_1", "flk_id1", "developer"}},
		{args: []string{"bots", "get", "none"}, requests: []string{"GET /v1/projects/none/bot"}, out: []string{"404"}, fails: true},
		{args: []string{"bots", "create", "web", "--roles", "developer, reviewer"}, requests: []string{"POST " + path + ` {"hive_role_assignments":["developer","reviewer"]}`}, out: []string{"flk_new"}},
		{args: []string{"bots", "create", "web", "--json"}, requests: []string{"POST " + path + " {}"}, out: []string{`"plaintext_api_key": "flk_new"`}},
		{args: []string{"bots", "create", "web", "--api-key-file", key, "--api-key-id", "flk_id"}, requests: []string{"POST " + path + ` {"api_key":"flk_mine","api_key_id":"flk_id","bring_your_own_key":true}`}},
		{args: []string{"bots", "create", "web", "--api-key-file", empty}, out: []string{"no key"}, fails: true},
		{args: []string{"bots", "create", "web", "--api-key-id", "flk_id"}, out: []string{"--api-key-file"}, fails: true},
		{args: []string{"bots", "create", "locked"}, requests: []string{"POST /v1/projects/locked/bot {}"}, out: []string{"403"}, fails: true},
		{args: []string{"bots", "rotate-key", "web"}, requests: []string{"POST " + path + "/rotate-key"}, out: []string{"flk_rotated"}},
		{args: []string{"bots", "delete", "web"}, requests: []string{"DELETE " + path}, out: []string{"Deleted the bot of web"}},
		{args: []string{"bots", "delete", "web", "--json"}, requests: []string{"DELETE " + path}, out: []string{`"deleted": true`}},
		{args: []string{"bots", "delete", "locked"}, requests: []string{"DELETE /v1/projects/locked/bot"}, out: []string{"403"}, fails: true},
	})
}

func TestCLI_ItemsAttachmentDelete(t *testing.T) {
	const path = "DELETE /v1/items/wi_1/attachments/"
	url, tok, requests := cliServer(t, map[string]string{path + "att_1": "", path + "att_locked": "403"})
	del := func(args ...string) []string { return append([]string{"items", "attachment", "delete"}, args...) }
	runCases(t, url, tok, requests, []cliCase{
		{args: del("wi_1", "att_1"), requests: []string{path + "att_1"}, out: []string{"Deleted att_1 of wi_1"}},
		{args: del("wi_1", "att_1", "--json"), requests: []string{path + "att_1"}, out: []string{`"deleted": true`, `"id": "att_1"`}},
		{args: del("wi_1", "att_locked"), requests: []string{path + "att_locked"}, out: []string{"403"}, fails: true},
		{args: del("wi_1", "att_9"), requests: []string{path + "att_9"}, out: []string{"404"}, fails: true},
		{args: del("wi_1"), fails: true},
	})
}

func TestCLI_ProjectsRetention(t *testing.T) {
	const path = "/v1/projects/web"
	url, tok, requests := cliServer(t, map[string]string{
		"GET " + path:               `{"id":"prj_1","key":"web"}`,
		"PATCH " + path:             `{"id":"prj_1","key":"web","retention_days":90}`,
		"PATCH /v1/projects/locked": "403",
	})
	set := func(args ...string) []string { return append([]string{"projects", "update"}, args...) }
	runCases(t, url, tok, requests, []cliCase{
		{args: []string{"projects", "get", "web"}, requests: []string{"GET " + path}, out: []string{"RETENTION_DAYS", "permanent"}},
		{args: set("web", "--retention-days", "90"), requests: []string{"PATCH " + path + ` {"retention_days":90}`}, out: []string{"RETENTION_DAYS", "90"}},
		{args: set("web", "--retention-days", "permanent", "--json"), requests: []string{"PATCH " + path + ` {"clear_retention_days":true}`}, out: []string{`"retention_days": 90`}},
		{args: set("web", "--retention-days", "0"), out: []string{"not a number of days"}, fails: true},
		{args: set("web", "--retention-days", "soon"), out: []string{"not a number of days"}, fails: true},
		{args: set("web"), out: []string{"retention-days"}, fails: true},
		{args: set("locked", "--retention-days", "30"), requests: []string{`PATCH /v1/projects/locked {"retention_days":30}`}, out: []string{"403"}, fails: true},
	})
}

func TestCLI_ProjectsStorage(t *testing.T) {
	const first = "GET /v1/storage/usage?bucket_kind=project&page_size=200"
	const second = "GET /v1/storage/usage?bucket_kind=project&page_size=200&page_token=p2"
	url, tok, requests := cliServer(t, map[string]string{
		first:                      `{"service":"flow","buckets":[{"kind":"project","id":"prj_1","name":"website","live_bytes":"500","estimated_reclaimable_bytes":"0"}],"next_page_token":"p2"}`,
		second:                     `{"service":"flow","buckets":[{"kind":"project","id":"prj_2","name":"unknown size"}]}`,
		"GET /v1/projects/web":     `{"id":"prj_1","key":"web"}`,
		"GET /v1/projects/two":     `{"id":"prj_2","key":"two"}`,
		"GET /v1/projects/nothing": `{"id":"prj_3","key":"nothing"}`,
	})
	runCases(t, url, tok, requests, []cliCase{
		{args: []string{"projects", "storage"}, requests: []string{first, second}, out: []string{"prj_1  website       500    0\n", "prj_2  unknown size  -      -\n"}},
		{args: []string{"projects", "storage", "web"}, requests: []string{"GET /v1/projects/web", first}, out: []string{"website"}},
		{args: []string{"projects", "storage", "two", "--json"}, requests: []string{"GET /v1/projects/two", first, second}, out: []string{`"id": "prj_2"`}},
		{args: []string{"projects", "storage", "nothing"}, requests: []string{"GET /v1/projects/nothing", first, second}, out: []string{"No attachments"}},
		{args: []string{"projects", "storage", "hidden"}, requests: []string{"GET /v1/projects/hidden"}, out: []string{"404"}, fails: true},
	})
	if out, _, err := runCLI(t, url, tok, "projects", "storage", "two", "--json"); err != nil || strings.Contains(out, "prj_1") || strings.Contains(out, "next_page_token") {
		t.Errorf("one project: %q, %v", out, err)
	}
}

func TestCLI_ItemsCreateIdempotencyKey(t *testing.T) {
	const path = "POST /v1/instances/web/items"
	url, tok, requests := cliServer(t, map[string]string{path: `{"id":"wi_1","current_step_id":"stp_1"}`})
	create := func(args ...string) []string {
		return append([]string{"items", "create", "web", "--title", "t"}, args...)
	}
	runCases(t, url, tok, requests, []cliCase{
		{args: create("--idempotency-key", "k 1"), requests: []string{path + ` {"idempotency_key":"k 1","priority":"normal","title":"t"}`}, out: []string{"wi_1"}},
		{args: create(), requests: []string{path + ` {"priority":"normal","title":"t"}`}, out: []string{"wi_1"}},
		{args: create("--idempotency-key", ""), out: []string{"--idempotency-key"}, fails: true},
	})
}
