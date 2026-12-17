// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
)

var upstreamPRRoute = regexp.MustCompile(`^/api/v1/repos/(.+)/upstream/prs/([0-9]+)(/merge|/close|/review)?$`)

// ServeUpstreamPRsViaGitHub serves Combine's upstream PR API
// (/api/v1/repos/{repo}/upstream/prs/{n}[/merge|/close]) by calling a fake
// GitHub REST API at githubURL() for the same repository, so that tests whose
// GitHub fake records PR reads and writes keep working when Flow goes through
// Combine. It reports whether r was such a request.
func ServeUpstreamPRsViaGitHub(w http.ResponseWriter, r *http.Request, githubURL func() string) bool {
	m := upstreamPRRoute.FindStringSubmatch(r.URL.Path)
	if m == nil {
		return false
	}
	repo, num, action := m[1], m[2], m[3]
	pr := "/repos/" + repo + "/pulls/" + num
	gh := func(method, path string, body any) (int, map[string]any) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequestWithContext(r.Context(), method, githubURL()+path, rd)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return http.StatusBadGateway, nil
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	writeErr := func(status int, code, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "error": msg})
	}
	writePR := func(p map[string]any) {
		head, _ := p["head"].(map[string]any)
		base, _ := p["base"].(map[string]any)
		merged, _ := p["merged"].(bool)
		if p["merged_at"] != nil {
			merged = true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": p["number"], "title": p["title"], "body": p["body"], "state": p["state"], "merged": merged,
			"source_branch": head["ref"], "head_sha": head["sha"], "target_branch": base["ref"], "base_sha": base["sha"],
			"url": p["html_url"],
		})
	}
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	switch {
	case r.Method == http.MethodGet && action == "":
		status, p := gh(http.MethodGet, pr, nil)
		if status != http.StatusOK {
			writeErr(http.StatusNotFound, "not_found", "pull request not found")
			return true
		}
		writePR(p)
	case r.Method == http.MethodPost && action == "/merge":
		body := map[string]any{"sha": in["head_sha"]}
		if v, ok := in["merge_method"]; ok {
			body["merge_method"] = v
		}
		if v, ok := in["commit_title"]; ok {
			body["commit_title"] = v
		}
		status, res := gh(http.MethodPut, pr+"/merge", body)
		switch {
		case status == http.StatusConflict:
			writeErr(http.StatusConflict, "head_sha_mismatch", "head branch was modified")
		case status == http.StatusMethodNotAllowed:
			msg, _ := res["message"].(string)
			writeErr(http.StatusConflict, "not_mergeable", msg)
		case status >= http.StatusBadRequest:
			writeErr(status, "", "merge failed")
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": res["sha"], "merged": res["merged"], "message": res["message"]})
		}
	case r.Method == http.MethodPost && action == "/close":
		if status, _ := gh(http.MethodPost, "/repos/"+repo+"/issues/"+num+"/comments", map[string]any{"body": in["comment"]}); status >= http.StatusBadRequest {
			writeErr(status, "", "comment failed")
			return true
		}
		status, p := gh(http.MethodPatch, pr, map[string]any{"state": "closed"})
		if status >= http.StatusBadRequest {
			writeErr(status, "", "close failed")
			return true
		}
		writePR(p)
	default:
		writeErr(http.StatusNotFound, "not_found", "no such route")
	}
	return true
}
