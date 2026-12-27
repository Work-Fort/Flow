// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestTeamClient(t *testing.T) {
	code, body := http.StatusOK, `{"etag":"x","team_count":1,"teams":[{"id":"tm_1","slug":"core","display_name":"Core",
		"members":[{"kind":"agent","principal":"agt_1","username":"flow-lead","can_hold_handle":true}],
		"projects":[{"id":"prj_1","name":"flow"}]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != TeamsPath {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c, err := NewTeamClient(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	got, err := c.ListTeams(ctx)
	if err != nil || len(got) != 1 || got[0].Slug != "core" || got[0].Members[0].Username != "flow-lead" || got[0].Projects[0].Name != "flow" {
		t.Fatalf("teams = %+v, %v", got, err)
	}
	body = `{}`
	if _, err := c.ListTeams(ctx); err == nil {
		t.Error("an answer without a list is not an empty directory")
	}
	for _, body = range []string{`{"etag":"x"}`, `{"team_count":0}`, `{"etag":"x","teams":[]}`} {
		if got, err := c.ListTeams(ctx); err != nil || len(got) != 0 {
			t.Errorf("%s: %v %v, want an empty directory", body, got, err)
		}
	}
	body = `{"etag":"x","team_count":2,"teams":[{"id":"tm_1"}]}`
	if _, err := c.ListTeams(ctx); err == nil {
		t.Error("a directory that misses a team was accepted")
	}
	code = http.StatusForbidden
	if _, err := c.ListTeams(ctx); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("403: %v", err)
	}
}

// Vectors lead-removed-changes-etag and lead-directory-unavailable: every read
// asks Hive, and only a 304 to that very request brings the last answer back.
func TestTeamClientRevalidates(t *testing.T) {
	code, etag, lead := http.StatusOK, `"dir-1"`, `"lead-1"`
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Get("If-None-Match"))
		if code == http.StatusOK && etag != "" && r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"team_count":1,"teams":[{"id":"tm_1","slug":"a","projects":[{"id":"prj_1","name":"orbit","lead_agent_ids":[` + lead + `]}]}]}`))
	}))
	t.Cleanup(srv.Close)
	c, err := NewTeamClient(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	read := func(want ...string) {
		t.Helper()
		got, err := c.ListTeams(t.Context())
		if err != nil || len(got) != 1 || !slices.Equal(got[0].Projects[0].LeadAgentIDs, want) {
			t.Fatalf("teams = %+v, %v, want the Leads %v", got, err, want)
		}
		clear(got[0].Projects[0].LeadAgentIDs) // the caller's copy
	}
	read("lead-1")
	read("lead-1")
	etag, lead = `"dir-2"`, ""
	read()
	code = http.StatusServiceUnavailable
	if got, err := c.ListTeams(t.Context()); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("without Hive: %v, %v", got, err)
	}
	code, etag = http.StatusOK, ""
	read()
	read()
	if want := []string{"", `"dir-1"`, `"dir-1"`, `"dir-2"`, `"dir-2"`, ""}; !slices.Equal(asked, want) {
		t.Errorf("asked with %q, want %q", asked, want)
	}
	code = http.StatusNotModified
	if got, err := c.ListTeams(t.Context()); err == nil {
		t.Errorf("a 304 to an unconditional request counts: %v", got)
	}
}

// Hive's credential_share reaches the candidate; the implicit share rule
// depends on it.
func TestDecodeCandidates_CredentialShare(t *testing.T) {
	set, err := decodeCandidates([]byte(`{"agent_id":"agt_1","candidates":[{"id":"a","credential_source":"auth_share","credential_share":"workfort-auth/claude-work"},{"id":"b","credential_source":"secret"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Candidates) != 2 || set.Candidates[0].CredentialShare != "workfort-auth/claude-work" || set.Candidates[1].CredentialShare != "" {
		t.Errorf("candidates = %+v", set.Candidates)
	}
}
