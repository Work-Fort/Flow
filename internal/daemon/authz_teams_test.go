// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/policy"
)

func TestAuthorizeByTeam(t *testing.T) {
	ann := flowauth.Identity{Subject: "sub-1", Username: "ann"}
	external := ann
	external.External = true
	ops := domain.DirectoryTeam{ID: "team-1", Slug: "ops", Members: []domain.DirectoryMember{{Kind: "user", Principal: "sub-1", Username: "ann"}}}
	dir := &teamList{teams: []domain.DirectoryTeam{ops}}
	pol := staticPolicy{&policy.Policy{Flow: []policy.Rule{{Project: "*", Principals: []string{"team:ops"}, Capabilities: []string{policy.CapWorkItemRead}}}}}
	a := NewAuthzService(nil, pol).WithTeamDirectory(dir)
	may := func(id flowauth.Identity) bool {
		return a.Authorize(flowauth.ContextWithIdentity(t.Context(), id), policy.CapWorkItemRead, policy.ProjectRef{}) == nil
	}
	expire := func() { a.policyTeams.until = time.Time{} }

	if !may(ann) || may(external) || may(flowauth.Identity{Subject: "sub-2", Groups: []string{"team:ops", "ops"}}) {
		t.Error("only the member of the main issuer is in the team")
	}
	// An older answer is not used once Hive fails.
	expire()
	dir.err = errors.New("down")
	if may(ann) {
		t.Error("allowed while hive is down")
	}
	if err := a.GuardKeyIdentity(flowauth.ContextWithIdentity(t.Context(), flowauth.Identity{Subject: "x"}), "new", policy.ProjectRef{}, nil); err == nil {
		t.Error("a key was allowed while the teams are unknown")
	}
	expire()
	dir.err = nil
	if !may(ann) {
		t.Error("refused after hive is back")
	}
	expire()
	dir.teams = []domain.DirectoryTeam{ops, {ID: "team-2", Slug: "ops"}}
	if may(ann) {
		t.Error("an ambiguous slug gave a right")
	}
	expire()
	dir.teams = nil
	if may(ann) {
		t.Error("a removed member kept the right")
	}
}

// A caller gets nothing from a team member of the other kind with their name.
func TestTeamRulesKeepTheKind(t *testing.T) {
	dir := &teamList{teams: []domain.DirectoryTeam{{ID: "team-1", Slug: "ops", Members: []domain.DirectoryMember{
		{Kind: "user", Principal: "sub-1", Username: "ann"}, {Kind: "agent", Principal: "lead-1"}}}}}
	pol := staticPolicy{&policy.Policy{Flow: []policy.Rule{{Project: "*", Principals: []string{"team:ops"}, Capabilities: []string{policy.CapWorkItemRead}}}}}
	a := NewAuthzService(nil, pol).WithTeamDirectory(dir)
	for _, tc := range []struct {
		name string
		id   flowauth.Identity
		want bool
	}{
		{"person", flowauth.Identity{Subject: "sub-1", Username: "ann", AuthMethod: "oidc"}, true},
		{"person called like the agent", flowauth.Identity{Subject: "sub-2", Username: "lead-1", AuthMethod: "oidc"}, false},
		{"agent's certificate", flowauth.Identity{Subject: "lead-1", Username: "lead-1", AuthMethod: "mtls"}, true},
		{"agent's key", flowauth.Identity{Subject: "lead-1", Username: "lead-1", AuthMethod: "key", AgentKey: true}, true},
		{"agent called like the person", flowauth.Identity{Subject: "ann", Username: "ann", AuthMethod: "mtls"}, false},
	} {
		if got := a.Authorize(flowauth.ContextWithIdentity(t.Context(), tc.id), policy.CapWorkItemRead, policy.ProjectRef{}) == nil; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// serveWithoutKeepAlive starts a server that leaves no idle connections behind:
// their goroutines would keep the clock of a synctest bubble from advancing.
func serveWithoutKeepAlive(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.SetKeepAlivesEnabled(false)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// testIdP is an OIDC issuer. All of them use the same key ID.
type testIdP struct {
	url string
	key *rsa.PrivateKey
}

func newTestIdP(t *testing.T) *testIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &testIdP{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": p.url, "jwks_uri": p.url + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &key.PublicKey, KeyID: "kid-1", Algorithm: string(jose.RS256), Use: "sig"}}})
	})
	p.url = serveWithoutKeepAlive(t, mux).URL
	return p
}

// token signs a token with p's key that claims to be from iss.
func (p *testIdP) token(t *testing.T, iss, aud, sub, username string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, (&jose.SignerOptions{}).WithHeader("kid", "kid-1"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": iss, "aud": aud, "sub": sub, "preferred_username": username,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// teamHive is a Hive whose team directory a test can change or break.
type teamHive struct {
	url   string
	mu    sync.Mutex
	down  bool
	teams map[string][]map[string]string // members by slug
	// people is the principal directory; set it before the first request.
	people []domain.Principal
}

func newTeamHive(t *testing.T) *teamHive {
	t.Helper()
	h := &teamHive{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+hiveinfra.TeamsPath, func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		teams := []map[string]any{}
		for slug, members := range h.teams {
			teams = append(teams, map[string]any{"id": "tm-" + slug, "slug": slug, "members": members})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"team_count": len(teams), "teams": teams})
	})
	mux.HandleFunc("GET /v1/directory/principals", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"etag": "e", "principals": append([]domain.Principal{}, h.people...)})
	})
	h.url = serveWithoutKeepAlive(t, mux).URL
	return h
}

func (h *teamHive) set(down bool, teams map[string][]map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.down, h.teams = down, teams
}

func teamUser(sub, username string) map[string]string {
	return map[string]string{"kind": "user", "principal": sub, "username": username}
}

// crossTeamServer is Flow's HTTP handler with a project, an instance and a work
// item for each of two teams, whose policy rules name only their own project.
type crossTeamServer struct {
	t       *testing.T
	store   domain.Store
	handler http.Handler
}

// Testers have usernames without a prefix. edit changes the policy first.
func newCrossTeamServer(t *testing.T, main, tester *testIdP, hive *teamHive, edit ...func(*policy.Policy)) *crossTeamServer {
	t.Helper()
	ctx := t.Context()
	store := hiveTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Key: "sdlc", Name: "sdlc"}))
	must(store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_k", Key: "kanban", Name: "kanban", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_todo", TemplateID: "tpl_k", Key: "todo", Name: "todo", Type: domain.StepTypeTask},
			{ID: "stp_done", TemplateID: "tpl_k", Key: "done", Name: "done", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{{ID: "trn_done", TemplateID: "tpl_k", Key: "finish", Name: "finish", FromStepID: "stp_todo", ToStepID: "stp_done"}},
	}))
	caps := []string{"project:read", "project:write", policy.CapInstanceRead, "instance:write",
		policy.CapWorkItemRead, policy.CapWorkItemWrite, policy.CapWorkItemTransition}
	var rules []policy.Rule
	for _, x := range []string{"a", "b"} {
		prj, ins := "prj_team_"+x, "ins_team_"+x
		must(store.CreateProject(ctx, &domain.Project{ID: prj, Name: "project-" + x, ChannelName: "#project-" + x, VocabularyID: "voc_sdlc"}))
		must(store.CreateInstance(ctx, &domain.WorkflowInstance{ID: ins, Key: "board-" + x, Name: "board-" + x, TemplateID: "tpl_k",
			TemplateVersion: 1, TeamID: "tm-team-" + x, ProjectID: prj, Status: domain.InstanceStatusActive}))
		must(store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_" + x, InstanceID: ins, Title: "seeded", CurrentStepID: "stp_todo", Priority: domain.PriorityNormal}))
		rules = append(rules, policy.Rule{Project: prj, Principals: []string{"team:team-" + x}, Capabilities: caps})
	}
	mgr, err := policy.NewManager(ctx, store, nil, nil)
	must(err)
	pol := &policy.Policy{Flow: rules}
	for _, e := range edit {
		e(pol)
	}
	_, err = mgr.Replace(ctx, policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}, pol)
	must(err)

	provider := func(cfg flowauth.OIDCConfig) *flowauth.OIDCProvider {
		p, err := flowauth.NewOIDCProvider(ctx, cfg)
		must(err)
		t.Cleanup(p.Close)
		return p
	}
	ns := flowauth.Namespace{SubjectPrefix: "tester:", GroupsPrefix: "tester:"}
	validator, err := flowauth.NewMultiIssuer(
		provider(flowauth.OIDCConfig{Issuer: main.url, ClientID: "flow"}),
		provider(flowauth.OIDCConfig{Issuer: tester.url, ClientID: "flow-testers", Namespace: &ns}),
	)
	must(err)
	hiveCfg := svcclient.Config{Name: "hive", BaseURL: hive.url, Token: "test"}
	adapter, err := hiveinfra.NewWithConfig(hiveCfg)
	must(err)
	dir, err := hiveinfra.NewDirectory(hiveCfg)
	must(err)
	teams, err := hiveinfra.NewTeamClient(hiveCfg)
	must(err)
	srv, _ := NewServer(ServerConfig{
		Evaluators: evaluators.New(),
		Store:      store, Policy: mgr, Health: NewHealthService(),
		OIDCValidator: validator, OIDCIssuer: main.url,
		ExternalNamespaces: []flowauth.Namespace{ns}, ExternalIssuers: map[string]flowauth.Namespace{tester.url: ns},
		Hive: Hive{Identity: adapter, Agents: adapter, Switches: adapter, Principals: dir, Teams: teams},
	})
	return &crossTeamServer{t: t, store: store, handler: srv.Handler}
}

// call sends a request and decodes a successful answer into out, if given.
func (s *crossTeamServer) call(token, method, path string, body, out any) int {
	s.t.Helper()
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			s.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	s.handler.ServeHTTP(rr, req)
	if out != nil && rr.Code < 300 {
		if err := json.Unmarshal(rr.Body.Bytes(), out); err != nil {
			s.t.Fatalf("%s %s: %v: %s", method, path, err, rr.Body)
		}
	}
	return rr.Code
}

// projects returns the IDs of the projects that the caller sees.
func (s *crossTeamServer) projects(token string) []string {
	s.t.Helper()
	var list []struct{ ID string }
	if code := s.call(token, http.MethodGet, "/v1/projects", nil, &list); code != http.StatusOK {
		s.t.Errorf("GET /v1/projects = %d, want 200", code)
	}
	ids := []string{}
	for _, p := range list {
		ids = append(ids, p.ID)
	}
	return ids
}

type teamCall struct {
	method, path string
	body         any
	ok           int // status for a caller with the right
}

// teamCalls are the reads and writes of the project, instance and work item of
// team x ("a" or "b"). The last one moves the item, so it works only once.
func teamCalls(x string) []teamCall {
	ins, item := "/v1/instances/ins_team_"+x, "/v1/items/wi_"+x
	return []teamCall{
		{http.MethodGet, "/v1/projects/prj_team_" + x, nil, http.StatusOK},
		{http.MethodGet, ins, nil, http.StatusOK},
		{http.MethodGet, ins + "/items", nil, http.StatusOK},
		{http.MethodGet, item, nil, http.StatusOK},
		{http.MethodPost, ins + "/items", map[string]any{"title": "new"}, http.StatusCreated},
		{http.MethodPatch, item, map[string]any{"title": "changed"}, http.StatusOK},
		{http.MethodPost, item + "/comments", map[string]any{"body": "hello"}, http.StatusCreated},
		{http.MethodPost, item + "/transition", map[string]any{"transition_id": "trn_done"}, http.StatusOK},
	}
}

// wantAll makes every call of team x and expects status want, or success if
// want is 0.
func (s *crossTeamServer) wantAll(who, token, x string, want int) {
	s.t.Helper()
	for _, c := range teamCalls(x) {
		status := want
		if status == 0 {
			status = c.ok
		}
		if got := s.call(token, c.method, c.path, c.body, nil); got != status {
			s.t.Errorf("%s: %s %s = %d, want %d", who, c.method, c.path, got, status)
		}
	}
}

// wantUntouched checks that no refused call changed anything of team x.
func (s *crossTeamServer) wantUntouched(x string) {
	s.t.Helper()
	items, err := s.store.ListWorkItemsStacked(s.t.Context(), domain.WorkItemFilter{InstanceID: "ins_team_" + x, IncludeIcebox: true})
	if err != nil {
		s.t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "wi_"+x || items[0].Title != "seeded" || items[0].CurrentStepID != "stp_todo" {
		s.t.Errorf("refused calls changed the items of team %s: %+v", x, items)
	}
	comments, err := s.store.ListWorkItemComments(s.t.Context(), "wi_"+x)
	if err != nil || len(comments) != 0 {
		s.t.Errorf("refused calls commented on wi_%s: %d comments, %v", x, len(comments), err)
	}
}

// A person reaches the work items of their own Hive team only, from the signed
// token to the answer of the HTTP handler.
func TestHTTP_CrossTeamWorkItemAuthz(t *testing.T) {
	main, tester, unknown, hive := newTestIdP(t), newTestIdP(t), newTestIdP(t), newTeamHive(t)
	bobsTeam := []map[string]string{teamUser("sub-b", "bob")}
	both := map[string][]map[string]string{"team-a": {teamUser("sub-a", "ann")}, "team-b": bobsTeam}
	withoutAnn := map[string][]map[string]string{"team-a": {}, "team-b": bobsTeam}

	t.Run("own team only", func(t *testing.T) {
		hive.set(false, both)
		s := newCrossTeamServer(t, main, tester, hive)
		ann := main.token(t, main.url, "flow", "sub-a", "ann")
		bob := main.token(t, main.url, "flow", "sub-b", "bob")

		if got := s.projects(ann); !slices.Equal(got, []string{"prj_team_a"}) {
			t.Errorf("ann sees projects %v, want only prj_team_a", got)
		}
		if got := s.projects(bob); !slices.Equal(got, []string{"prj_team_b"}) {
			t.Errorf("bob sees projects %v, want only prj_team_b", got)
		}
		s.wantAll("ann on team b", ann, "b", http.StatusForbidden)
		s.wantUntouched("b")
		s.wantAll("bob on team a", bob, "a", http.StatusForbidden)
		s.wantUntouched("a")

		// The same calls work for the members, so the refusals are about the team.
		s.wantAll("ann on team a", ann, "a", 0)
		s.wantAll("bob on team b", bob, "b", 0)

		var created struct{ ID string }
		if code := s.call(ann, http.MethodPost, "/v1/instances/ins_team_a/items", map[string]any{"title": "ann's"}, &created); code != http.StatusCreated || created.ID == "" {
			t.Fatalf("create = %d, id %q", code, created.ID)
		}
		item := "/v1/items/" + created.ID
		if code := s.call(ann, http.MethodPatch, item, map[string]any{"title": "renamed"}, nil); code != http.StatusOK {
			t.Errorf("ann PATCH own item = %d, want 200", code)
		}
		if code := s.call(ann, http.MethodPost, item+"/comments", map[string]any{"body": "hi"}, nil); code != http.StatusCreated {
			t.Errorf("ann comments on own item = %d, want 201", code)
		}
		if code := s.call(bob, http.MethodGet, item, nil, nil); code != http.StatusForbidden {
			t.Errorf("bob GET ann's new item = %d, want 403", code)
		}
	})

	t.Run("issuers", func(t *testing.T) {
		// Even a directory that lists the tester as a member gives them nothing.
		hive.set(false, map[string][]map[string]string{
			"team-a": {teamUser("sub-a", "ann"), teamUser("tester:sub-a", "ann")}, "team-b": bobsTeam})
		s := newCrossTeamServer(t, main, tester, hive)

		for name, token := range map[string]string{
			"unknown issuer":            unknown.token(t, unknown.url, "flow", "sub-a", "ann"),
			"wrong audience":            main.token(t, main.url, "other", "sub-a", "ann"),
			"main issuer, unknown key":  unknown.token(t, main.url, "flow", "sub-a", "ann"),
			"main issuer, tester's key": tester.token(t, main.url, "flow", "sub-a", "ann"),
			"tester issuer, main's aud": tester.token(t, tester.url, "flow", "sub-a", "ann"),
			"main issuer, tester's aud": main.token(t, main.url, "flow-testers", "sub-a", "ann"),
		} {
			if code := s.call(token, http.MethodGet, "/v1/projects", nil, nil); code != http.StatusUnauthorized {
				t.Errorf("%s: GET /v1/projects = %d, want 401", name, code)
			}
			s.wantAll(name, token, "a", http.StatusUnauthorized)
		}

		external := tester.token(t, tester.url, "flow-testers", "sub-a", "ann")
		if got := s.projects(external); len(got) != 0 {
			t.Errorf("the tester sees projects %v, want none", got)
		}
		s.wantAll("tester on team a", external, "a", http.StatusForbidden)
		s.wantAll("tester on team b", external, "b", http.StatusForbidden)
		s.wantUntouched("a")
		s.wantUntouched("b")
	})

	// In a bubble, so that the team directory's cache expires without waiting.
	t.Run("membership ends or is unknown", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			hive.set(false, both)
			s := newCrossTeamServer(t, main, tester, hive)
			ann := main.token(t, main.url, "flow", "sub-a", "ann")
			read := func(when string, want int) {
				t.Helper()
				if code := s.call(ann, http.MethodGet, "/v1/items/wi_a", nil, nil); code != want {
					t.Errorf("%s: GET /v1/items/wi_a = %d, want %d", when, code, want)
				}
			}
			read("member", http.StatusOK)

			hive.set(false, withoutAnn)
			time.Sleep(teamsKept)
			s.wantAll("removed member", ann, "a", http.StatusForbidden)

			hive.set(false, both)
			time.Sleep(teamsKept)
			read("member again", http.StatusOK)

			hive.set(true, both)
			time.Sleep(teamsKept)
			s.wantAll("directory down", ann, "a", http.StatusForbidden)

			hive.set(false, both)
			time.Sleep(teamsRetry)
			read("directory back", http.StatusOK)
			s.wantUntouched("a")
		})
	})
}

func hiveTestStore(t *testing.T) domain.Store {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
