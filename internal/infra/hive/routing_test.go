// SPDX-License-Identifier: Apache-2.0
package hive_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestResolveCandidates(t *testing.T) {
	var body, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != hive.ResolveCandidatesPath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		body, auth = string(b), r.Header.Get("Authorization")
		if body == `{"agent":"ghost"}` {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"agent_id":"agt_1","canonical_model":"opus","strategy":"drain_soonest_reset","avoid_cold_start":true,
"candidates":[{"id":"a:opus","tier":"subscription","credential_source":"auth_share","allot":{"provider":"anthropic","account":"a","group":"max"},
"profile":{"account":"a","account_kind":"subscription","runtime":"claude-acp","harness":"claude","provider":"anthropic","model":"opus","base_url":"","credential_ref":"auth-a","settings":{"k":"v"},"new":1}}]}`)
	}))
	defer srv.Close()
	c, err := hive.NewCandidateClient(svcclient.Config{BaseURL: srv.URL + "/", Token: "hvk_x"})
	if err != nil {
		t.Fatal(err)
	}
	set, err := c.ResolveCandidates(context.Background(), domain.CandidateRequest{Agent: "flow-dev", Model: "opus"})
	if err != nil {
		t.Fatal(err)
	}
	if body != `{"agent":"flow-dev","model":"opus"}` || auth != "Bearer hvk_x" {
		t.Errorf("body = %s, auth = %q", body, auth)
	}
	if set.AgentID != "agt_1" || set.Strategy != "drain_soonest_reset" || set.AvoidColdStart == nil || !*set.AvoidColdStart || len(set.Candidates) != 1 {
		t.Fatalf("set = %+v", set)
	}
	cand := set.Candidates[0]
	if cand.ID != "a:opus" || cand.Tier != "subscription" || cand.CredentialSource != domain.CredentialSourceAuthShare ||
		cand.Allot != (domain.CandidateAllot{Provider: "anthropic", Account: "a", Group: "max"}) ||
		cand.Profile.Runtime != "claude-acp" || cand.Profile.CredentialRef != "auth-a" || cand.Profile.Model != "opus" {
		t.Errorf("candidate = %+v", cand)
	}
	if want := `{"account":"a","account_kind":"subscription","runtime":"claude-acp","harness":"claude","provider":"anthropic","model":"opus","base_url":"","credential_ref":"auth-a","settings":{"k":"v"},"new":1}`; string(cand.ProfileJSON) != want {
		t.Errorf("profile = %s", cand.ProfileJSON)
	}
	if _, err := c.ResolveCandidates(context.Background(), domain.CandidateRequest{Agent: "ghost"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown agent: err = %v", err)
	}
}
