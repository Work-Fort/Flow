// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestModelIssueClient(t *testing.T) {
	var code int
	var body string
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != ModelIssuesPath || r.Method != http.MethodGet {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	c, err := NewModelIssueClient(svcclient.Config{BaseURL: srv.URL + "/", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	code, body = 200, `{"issues":[{"id":"mi_1","account":"claude-work","model":"claude-opus-4-5","display_name":"Claude Opus 4.5",
		"reason":"hidden","since":"2027-01-22T12:00:00Z","teams":[{"id":"tm_1","name":"WorkFort","inheriting_agents":12}],
		"agents":[{"id":"a","name":"hive-dev","team_id":"tm_1"}],"future":1}]}`
	got, err := c.ListModelIssues(ctx)
	if err != nil || len(got) != 1 || auth != "Bearer tok" {
		t.Fatalf("issues %+v err %v auth %q", got, err, auth)
	}
	i := got[0]
	if i.ID != "mi_1" || i.Reason != "hidden" || i.Since.Year() != 2027 || i.Teams[0].InheritingAgents != 12 || i.Agents[0].Name != "hive-dev" || i.URL != "" {
		t.Errorf("issue = %+v", i)
	}

	// The wire form leaves an empty list out.
	for _, empty := range []string{`{"issues":[]}`, `{"issues":null}`, `{}`} {
		code, body = 200, empty
		if got, err := c.ListModelIssues(ctx); err != nil || len(got) != 0 {
			t.Errorf("%s: %v %v", empty, got, err)
		}
	}
	for name, tc := range map[string]struct {
		code int
		body string
		want error
	}{
		"too old":    {404, `{}`, domain.ErrNotFound},
		"forbidden":  {403, `{}`, domain.ErrPermissionDenied},
		"down":       {503, `{}`, domain.ErrRuntimeUnavailable},
		"not json":   {200, `<html>`, nil},
		"empty body": {200, ``, nil},
	} {
		code, body = tc.code, tc.body
		got, err := c.ListModelIssues(ctx)
		if err == nil || got != nil {
			t.Errorf("%s: got %v, %v; want an error and no list", name, got, err)
		} else if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}
