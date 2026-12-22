// SPDX-License-Identifier: Apache-2.0
package hive_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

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

func TestResolveRuntimeImage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/runtime-images/resolve" || r.Header.Get("Authorization") != "Bearer hvk_x" {
			t.Errorf("request = %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		switch r.URL.RawQuery {
		case "runtime=native&tool_set=dev", "current_image=acp%3Av1&runtime=native":
			_, _ = io.WriteString(w, `{"runtime":"adjutant-native","tool_set":"dev","image":"native-dev:v2"}`)
		case "runtime=native&tool_set=none":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"title":"Not Found","status":404,"detail":"no image","runtime":"adjutant-native","tool_set":"none"}`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	a, err := hive.NewWithConfig(svcclient.Config{BaseURL: srv.URL, Token: "hvk_x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []*hivev1.ResolveRuntimeImageRequest{{Runtime: "native", ToolSet: "dev"}, {Runtime: "native", CurrentImage: "acp:v1"}} {
		if img, err := a.ResolveRuntimeImage(context.Background(), req); err != nil || img.GetImage() != "native-dev:v2" || img.GetToolSet() != "dev" {
			t.Errorf("%v: image = %v, %v", req, img, err)
		}
	}
	if _, err := a.ResolveRuntimeImage(context.Background(), &hivev1.ResolveRuntimeImageRequest{Runtime: "native", ToolSet: "none"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no image: err = %v", err)
	}
	if _, err := a.ResolveRuntimeImage(context.Background(), &hivev1.ResolveRuntimeImageRequest{Runtime: "x", ToolSet: "dev"}); err == nil || errors.Is(err, domain.ErrNotFound) {
		t.Errorf("Hive down: err = %v", err)
	}
}
