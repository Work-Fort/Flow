// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// principalsEnv serves GET /v1/principals for teams a and b: ann and bot-a are
// in a, bob and bot-b in b, and cat and bot-ab in both. bot-ab's primary team
// is b. ann, bob and ext may read the agents of one project only, root of all.
type principalsEnv struct {
	*actionEnv
	dir   *fakeDirectory
	teams *teamList
}

func oidcUser(name string) flowauth.Identity {
	return flowauth.Identity{Subject: "sub-" + name, Username: name, AuthMethod: "oidc"}
}

func directoryTeam(slug string, members ...string) domain.DirectoryTeam {
	t := domain.DirectoryTeam{ID: "tm-" + slug, Slug: slug}
	for _, m := range members {
		kind, name, _ := strings.Cut(m, ":")
		member := domain.DirectoryMember{Kind: kind, Principal: name, Username: name}
		if kind == "user" {
			member.Principal = "sub-" + name
		}
		t.Members = append(t.Members, member)
	}
	return t
}

func newPrincipalsEnv(t *testing.T) *principalsEnv {
	t.Helper()
	dir := &fakeDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-ann", Username: "ann", DisplayName: "Ann", Teams: []string{"team-a"}, Enabled: true},
		{Kind: "user", Principal: "sub-bob", Username: "bob", DisplayName: "Bob Secret", Teams: []string{"team-b"}, Enabled: true},
		{Kind: "user", Principal: "sub-cat", Username: "cat", DisplayName: "Cat", Teams: []string{"team-a", "team-b"}, Enabled: true},
		{Kind: "agent", Principal: "bot-a", Username: "bot-a", Teams: []string{"team-a"}, TeamID: "tm-team-a", Enabled: true},
		{Kind: "agent", Principal: "bot-ab", Username: "bot-ab", Teams: []string{"team-a", "team-b"}, TeamID: "tm-team-b", Enabled: true},
		{Kind: "agent", Principal: "bot-b", Username: "bot-b", Teams: []string{"team-b"}, TeamID: "tm-team-b", Enabled: true},
		{Kind: "user", Principal: "x:ext", Username: "ext", Teams: []string{"team-a"}, Enabled: true},
	}}
	teams := &teamList{teams: []domain.DirectoryTeam{
		directoryTeam("team-a", "user:ann", "user:cat", "agent:bot-a", "agent:bot-ab"),
		directoryTeam("team-b", "user:bob", "user:cat", "agent:bot-ab", "agent:bot-b"),
	}}
	e := newActionEnv(t, dir)
	e.authz.policy = staticPolicy{&policy.Policy{Flow: []policy.Rule{
		{Project: "alpha", Principals: []string{"ann", "bob", "bot-a", "x:ext", "stranger"}, Capabilities: []string{"agent:read"}},
		{Project: "*", Principals: []string{"root"}, Capabilities: []string{"agent:read"}},
		{Project: "*", Principals: []string{"reader"}, Capabilities: []string{"project:read"}},
		{Project: "*", Principals: []string{"admin"}, Capabilities: []string{policy.CapPolicyOperate}},
	}}}
	e.authz.WithTeamDirectory(teams)
	return &principalsEnv{actionEnv: e, dir: dir, teams: teams}
}

func (e *principalsEnv) get(id flowauth.Identity, query, ifNoneMatch string) (*httptest.ResponseRecorder, []domain.Principal) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/principals"+query, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(flowauth.ContextWithIdentity(req.Context(), id)))
	var out struct {
		Principals []domain.Principal `json:"principals"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Principals == nil {
			e.t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return rec, out.Principals
}

func (e *principalsEnv) sees(id flowauth.Identity, query string, want ...string) []domain.Principal {
	e.t.Helper()
	rec, list := e.get(id, query, "")
	got := []string{}
	for _, p := range list {
		got = append(got, p.Principal)
	}
	if rec.Code != http.StatusOK || !slices.Equal(got, append([]string{}, want...)) {
		e.t.Errorf("%s %q: %d %v, want %v", id.Subject, query, rec.Code, got, want)
	}
	return list
}

var teamA = []string{"sub-ann", "sub-cat", "bot-a", "bot-ab"}

func TestPrincipals_OnlySharedTeams(t *testing.T) {
	e := newPrincipalsEnv(t)
	before := slices.Clone(e.dir.list)
	for i := range before {
		before[i].Teams = slices.Clone(before[i].Teams)
	}
	for _, p := range e.sees(oidcUser("ann"), "", teamA...) {
		if !slices.Equal(p.Teams, []string{"team-a"}) {
			t.Errorf("%s has teams %v", p.Principal, p.Teams)
		}
		if want := map[string]string{"bot-a": "tm-team-a"}[p.Principal]; p.TeamID != want {
			t.Errorf("%s has team_id %q, want %q", p.Principal, p.TeamID, want)
		}
	}
	if rec, _ := e.get(oidcUser("ann"), "", ""); strings.Contains(rec.Body.String(), "team-b") {
		t.Errorf("team b shows: %s", rec.Body)
	}
	e.sees(oidcUser("bob"), "", "sub-bob", "sub-cat", "bot-ab", "bot-b")
	if !reflect.DeepEqual(before, e.dir.list) {
		t.Errorf("the shared directory changed: %+v", e.dir.list)
	}
}

func TestPrincipals_SearchTellsNothingHidden(t *testing.T) {
	e := newPrincipalsEnv(t)
	ann := oidcUser("ann")
	for _, q := range []string{"bob", "secret", "sub-bob", "bot-b", "team-b", "tm-team-b"} {
		e.sees(ann, "?q="+q)
	}
	e.sees(ann, "?q=cat", "sub-cat")
	e.sees(ann, "?kind=agent", "bot-a", "bot-ab")
	// The answer is the same as for a name that nobody has.
	hidden, _ := e.get(ann, "?q=bob", "")
	nobody, _ := e.get(ann, "?q=no-such", "")
	if hidden.Body.String() != nobody.Body.String() || hidden.Header().Get("ETag") != nobody.Header().Get("ETag") {
		t.Error("a hidden name differs from an unknown one")
	}
}

func TestPrincipals_WhoIsTheCaller(t *testing.T) {
	e := newPrincipalsEnv(t)
	ext := flowauth.Identity{Subject: "x:ext", Username: "ann", AuthMethod: "oidc", External: true}
	e.sees(flowauth.Identity{Subject: "bot-a", Username: "bot-a", AuthMethod: "mtls"}, "", teamA...)
	e.sees(flowauth.Identity{Subject: "ann", Username: "ann", AuthMethod: "key"}, "", teamA...)
	// In no team, whatever the username says.
	e.sees(ext, "", "x:ext")
	// A person is known by subject, not by a username someone else has.
	e.sees(flowauth.Identity{Subject: "sub-new", Username: "ann", AuthMethod: "oidc"}, "")
	// An agent called like a person is not that person.
	e.sees(flowauth.Identity{Subject: "ann", Username: "ann", AuthMethod: "mtls"}, "")
	e.sees(oidcUser("stranger"), "")
	// A key's name that fits two entries tells nothing about who it is.
	e.dir.list = append(e.dir.list, domain.Principal{Kind: "agent", Principal: "ann", Username: "ann"})
	e.sees(flowauth.Identity{Subject: "ann", Username: "ann", AuthMethod: "key"}, "")
}

func TestPrincipals_UnknownMembershipShowsOnlySelf(t *testing.T) {
	e := newPrincipalsEnv(t)
	e.teams.err = errors.New("down")
	if self := e.sees(oidcUser("ann"), "", "sub-ann"); len(self) == 1 && len(self[0].Teams) != 0 {
		t.Errorf("teams = %v from the old directory", self[0].Teams)
	}
	e.authz.WithTeamDirectory(nil)
	e.sees(oidcUser("ann"), "", "sub-ann")
}

func TestPrincipals_FullDirectoryNeedsEveryProject(t *testing.T) {
	e := newPrincipalsEnv(t)
	e.teams.err = errors.New("down") // not needed for it
	var all []string
	for _, p := range e.dir.list {
		all = append(all, p.Principal)
	}
	e.sees(oidcUser("admin"), "", all...)
	list := e.sees(oidcUser("root"), "", all...)
	if i := slices.Index(all, "bot-ab"); len(list) > i && (list[i].TeamID != "tm-team-b" || len(list[i].Teams) != 2) {
		t.Errorf("bot-ab = %+v", list[i])
	}
	e.authz.bootstrap = []string{"boss"}
	e.sees(oidcUser("boss"), "", all...)

	if rec, _ := e.get(oidcUser("reader"), "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("without agent:read = %d", rec.Code)
	}
}

func TestPrincipals_ETagIsTheCallersOwn(t *testing.T) {
	e := newPrincipalsEnv(t)
	ann := oidcUser("ann")
	first, _ := e.get(ann, "", "")
	tag := first.Header().Get("ETag")
	if tag == "" || first.Header().Get("Cache-Control") != "private, no-cache" || first.Header().Get("Vary") != "Authorization" {
		t.Fatalf("headers = %v", first.Header())
	}
	for _, match := range []string{tag, "W/" + tag, `"other", ` + tag} {
		if rec, _ := e.get(ann, "", match); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 || rec.Header().Get("ETag") != tag {
			t.Errorf("If-None-Match %s = %d %s", match, rec.Code, rec.Body)
		}
	}
	// Not for others: another team, or another member who sees the same.
	cat := oidcUser("cat")
	e.authz.policy = staticPolicy{&policy.Policy{Flow: []policy.Rule{{Project: "alpha", Principals: []string{"*"}, Capabilities: []string{"agent:read"}}}}}
	e.teams.teams = e.teams.teams[:1]
	for _, id := range []flowauth.Identity{oidcUser("bob"), cat} {
		if rec, _ := e.get(id, "", tag); rec.Code != http.StatusOK || rec.Header().Get("ETag") == tag {
			t.Errorf("%s with ann's ETag = %d", id.Username, rec.Code)
		}
	}

	// ann leaves team a. Hive's principal directory still says otherwise.
	e.teams.teams = []domain.DirectoryTeam{directoryTeam("team-a", "user:cat", "agent:bot-a", "agent:bot-ab")}
	rec, list := e.get(ann, "", tag)
	if rec.Code != http.StatusOK || len(list) != 1 || list[0].Principal != "sub-ann" || len(list[0].Teams) != 0 {
		t.Errorf("after leaving the team = %d %+v", rec.Code, list)
	}
}

// Flow's own checks read the whole directory, whatever its callers may see.
func TestPrincipals_InternalChecksSeeEveryone(t *testing.T) {
	e := newPrincipalsEnv(t)
	names := newReservedNames(nil)
	names.setDirectory(e.dir)
	e.sees(oidcUser("ann"), "", teamA...)
	if !names.isReserved(context.Background(), "bot-b") {
		t.Error("a hidden agent's name is free")
	}
	if sub, taken := names.takenBy(context.Background(), flowauth.Identity{Subject: "s", Username: "bob"}, nil); !taken || sub != "sub-bob" {
		t.Errorf("bob is taken by %q, %v", sub, taken)
	}
}
