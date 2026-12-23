// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
