// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// plainTesters is an additional issuer whose usernames have no prefix.
var plainTesters = []flowauth.Namespace{{SubjectPrefix: "tester:", GroupsPrefix: "tester:"}}

func tester(sub, username string, groups ...string) flowauth.Identity {
	return flowauth.Identity{Subject: "tester:" + sub, Username: username, Groups: groups, External: true, AuthMethod: "oidc"}
}

// An external caller with a plain username gets nothing that the policy gives
// that name, on any path. Rules for their subject or group do count.
func TestPlainExternalUsername_NoInternalGrants(t *testing.T) {
	ctx := t.Context()
	store := hiveTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "v"}))
	must(store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1}))
	must(store.CreateProject(ctx, &domain.Project{ID: "prj_flow", Name: "flow", ChannelName: "#flow", VocabularyID: "voc"}))
	inst := &domain.WorkflowInstance{ID: "ins_flow", Key: "board", TemplateID: "tpl", TemplateVersion: 1, Name: "flow", ProjectID: "prj_flow"}
	must(store.CreateInstance(ctx, inst))
	// The agent that worked under the name last gives its "self" project to nobody else.
	must(store.RecordAuditEvent(ctx, &domain.AuditEvent{Type: domain.AuditEventAgentClaimed, AgentID: "kevin", Project: "flow"}))

	const caps = `["work_item:read", "work_item:write", "instance:read", "agent:read"]`
	pol := mustPolicy(t, `{"groups": {"admins": ["kazw", "kevin"]}, "flow": [
		{"project": "*", "principals": ["kazw", "kevin", "group:admins", "team:core"], "capabilities": ["*"]},
		{"project": "flow", "instances": ["ins_flow"], "principals": ["kevin", "kazw"], "capabilities": ["work_item:read", "instance:read"]},
		{"project": "self", "principals": ["tester:*"], "capabilities": ["work_item:read"]},
		{"project": "flow", "principals": ["tester:sub-9", "group:tester:testers"], "capabilities": `+caps+`}]}`)
	teams := &teamList{teams: []domain.DirectoryTeam{{ID: "tm", Slug: "core", Members: []domain.DirectoryMember{
		{Kind: "user", Principal: "tester:sub-1", Username: "kevin"}, {Kind: "user", Principal: "sub-kaz", Username: "kazw"}}}}}
	dir := fixedDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "tester:sub-1", Username: "kevin", Enabled: true},
		{Kind: "user", Principal: "tester:sub-9", Username: "named", Enabled: true},
		{Kind: "user", Principal: "sub-kaz", Username: "kazw", Enabled: true},
	}}
	authz := NewAuthzService(store, pol, "kevin", "kazw").WithExternalNamespaces(plainTesters).WithTeamDirectory(teams).WithKnownPrincipals(dir, nil)
	flow := policy.ProjectRef{ID: "prj_flow", Name: "flow"}

	for name, c := range map[string]struct {
		id   flowauth.Identity
		want bool
	}{
		"internal person":            {flowauth.Identity{Subject: "sub-kaz", Username: "kazw", AuthMethod: "oidc"}, true},
		"external kevin":             {tester("sub-1", "kevin", "tester:admins"), false},
		"external kazw":              {tester("sub-1", "kazw"), false},
		"username of someone's rule": {tester("sub-1", "tester:sub-9"), false},
		"rule for the subject":       {tester("sub-9", "kazw"), true},
		"rule for a token group":     {tester("sub-1", "kazw", "tester:testers"), true},
	} {
		idCtx := flowauth.ContextWithIdentity(ctx, c.id)
		check := func(what string, got bool) {
			t.Helper()
			if got != c.want {
				t.Errorf("%s: %s allowed = %v, want %v", name, what, got, c.want)
			}
		}
		for _, capability := range []string{"work_item:read", "work_item:write"} {
			check("Authorize "+capability, authz.Authorize(idCtx, capability, flow) == nil)
		}
		check("AuthorizeAnywhere", authz.AuthorizeAnywhere(idCtx, "agent:read") == nil)
		check("AuthorizeAnyProject", authz.AuthorizeAnyProject(idCtx, "agent:read") == nil)
		check("ReadableInstances", len(authz.ReadableInstances(idCtx, "instance:read", []*domain.WorkflowInstance{inst})) == 1)
		some, err := authz.projectInstances(idCtx, store, "instance:read", "prj_flow")
		check("projectInstances", err == nil && len(some) == 1)
		check("authorizeStrict", authz.authorizeStrict(idCtx, c.id, "work_item:write", flow) == nil)
		if c.id.External {
			if authz.Authorize(idCtx, policy.CapPolicySuperAdmin, policy.ProjectRef{}) == nil {
				t.Errorf("%s is a super admin", name)
			}
			w := httptest.NewRecorder()
			NewAuthzService(store, nil, "kevin", "kazw").WithExternalNamespaces(plainTesters).WithRequirePolicy(true).
				denyWithoutPolicy(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(idCtx))
			if w.Code != http.StatusForbidden {
				t.Errorf("%s without a policy = %d, want 403", name, w.Code)
			}
			if u := policyChange(idCtx, authz, policy.RevisionAPI, "", nil).Caller.Username; u != "" {
				t.Errorf("%s changes the policy as %q", name, u)
			}
		}
	}
	if err := authz.GuardKeyIdentity(flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: "sub-kaz", Username: "kazw"}), "Kevin", flow, nil); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("key under an external person's bare username: %v, want denied", err)
	}
}

func TestPlainExternalUsername_GateResponder(t *testing.T) {
	pol := mustPolicy(t, `{"groups": {"admins": ["both"]}, "flow": [
		{"project": "*", "principals": ["kazw", "kevin", "unknown", "robot", "shared", "sub-shared", "sub-two", "tester:sub-two", "group:admins"], "capabilities": ["work_item:transition"]},
		{"project": "*", "principals": ["tester:sub-9", "tester:sub-both"], "capabilities": ["work_item:transition"]}]}`)
	dir := fixedDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-kaz", Username: "kazw", Enabled: true},
		{Kind: "agent", Principal: "agt-1", Username: "robot", Enabled: true},
		{Kind: "user", Principal: "tester:sub-1", Username: "kevin", Enabled: true},
		{Kind: "user", Principal: "tester:sub-9", Username: "named", Enabled: true},
		{Kind: "user", Principal: "sub-both", Username: "both", Enabled: true},
		{Kind: "user", Principal: "tester:sub-both", Username: "Both", Enabled: true},
		{Kind: "user", Principal: "tester:sub-two", Username: "two", Enabled: true},
		{Kind: "user", Principal: "tester:sub-2", Username: "two", Enabled: true},
		{Kind: "user", Principal: "sub-shared", Username: "shared", Enabled: true},
		{Kind: "agent", Principal: "agt-off", Username: "Shared"}, // without access, but it still has the name
	}}
	authz := NewAuthzService(nil, pol, "kevin").WithExternalNamespaces(plainTesters)
	for handle, want := range map[string]bool{
		"kazw": true, "robot": true, "named": true,
		"kevin": false, "Kevin": false, "both": false, "Both": false, "two": false, "shared": false,
		"tester:sub-9": false, // a handle is a username, not a subject
		"unknown":      false, // may be an external person that Hive doesn't list
	} {
		err := authz.AuthorizeGateResponder(t.Context(), dir, handle, "ins")
		if (err == nil) != want || err != nil && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s: %v, want allowed %v", handle, err, want)
		}
	}
	for name, d := range map[string]domain.PrincipalDirectory{"down": fixedDirectory{err: errors.New("down")}, "none": nil} {
		if err := authz.AuthorizeGateResponder(t.Context(), d, "kazw", "ins"); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("directory %s: %v, want denied", name, err)
		}
	}

	outside := externalCallers{authz.WithKnownPrincipals(dir, nil)}
	for name, want := range map[string]bool{"kazw": false, "robot": false, "kevin": true, "KEVIN": true, "both": true, "unknown": true, "tester:x": true} {
		if got := outside.OwnsName(t.Context(), name); got != want {
			t.Errorf("OwnsName(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestPlainExternalUsername_SignInCollisions(t *testing.T) {
	directory := dirFunc(func(context.Context) ([]domain.Principal, error) {
		return []domain.Principal{
			{Kind: "user", Principal: "sub-kaz", Username: "kazw", Enabled: true},
			{Kind: "user", Principal: "tester:sub-1", Username: "kevin", Enabled: true},
			{Kind: "agent", Principal: "agt-1", Username: "robot", Enabled: true},
		}, nil
	})
	internal := func(sub, username string) flowauth.Identity {
		return flowauth.Identity{Subject: sub, Username: username, AuthMethod: "oidc"}
	}
	agent := func(sub, username string) flowauth.Identity {
		id := internal(sub, username)
		id.Agent = true
		return id
	}
	for name, c := range map[string]struct {
		id      flowauth.Identity
		refused bool
	}{
		"internal owner":                    {internal("sub-kaz", "kazw"), false},
		"external owner":                    {tester("sub-1", "kevin"), false},
		"new external person":               {tester("sub-2", "zoe"), false},
		"external as internal":              {tester("sub-2", "kazw"), true},
		"external as internal, other case":  {tester("sub-2", "KazW"), true},
		"external as internal, with spaces": {tester("sub-2", " kazw "), true},
		"external as an internal subject":   {tester("sub-2", "sub-kaz"), true},
		"external as another external":      {tester("sub-2", "kevin"), true},
		"external as an external subject":   {tester("sub-2", "tester:sub-7"), true},
		"external as an agent":              {tester("sub-2", "robot"), true},
		"internal as external":              {internal("sub-x", "Kevin"), true},
		"internal as another internal":      {internal("sub-x", "kazw"), true},
		"marked agent as external":          {agent("sub-x", "kevin"), true},
		"marked agent under its own name":   {agent("sub-x", "robot"), false},
	} {
		names := newReservedNames(nil)
		names.setDirectory(directory)
		got, err := (&signInGuard{next: idValidator(c.id), names: names, external: plainTesters}).Validate(t.Context(), "")
		if errors.Is(err, flowauth.ErrReservedName) != c.refused || (err != nil) != c.refused {
			t.Errorf("%s: %v, want refused %v", name, err, c.refused)
		}
		if err == nil && (got.Subject != c.id.Subject || got.Username != c.id.Username || got.External != c.id.External) {
			t.Errorf("%s signed in as %+v", name, got)
		}
	}

	// While nobody can tell whose the username is, an external person goes by
	// their subject, and an internal one is not affected.
	names := newReservedNames(nil)
	names.setDirectory(dirFunc(func(context.Context) ([]domain.Principal, error) { return nil, domain.ErrRuntimeUnavailable }))
	for _, c := range []struct {
		id   flowauth.Identity
		want string
	}{{tester("sub-2", "kazw"), "tester:sub-2"}, {internal("sub-kaz", "kazw"), "kazw"}} {
		got, err := (&signInGuard{next: idValidator(c.id), names: names, external: plainTesters}).Validate(t.Context(), "")
		if err != nil || got.CanonicalName() != c.want {
			t.Errorf("hive down: %s signed in as %q, %v, want %q", c.id.Subject, got.CanonicalName(), err, c.want)
		}
	}

	// With a prefix one issuer's username can't be taken by another's person.
	two := append(slices.Clone(plainTesters), flowauth.Namespace{SubjectPrefix: "guest:", UsernamePrefix: "g-", GroupsPrefix: "guest:"})
	if _, err := (&signInGuard{next: idValidator(tester("sub-2", "g-dave")), names: newReservedNames(nil), external: two}).Validate(t.Context(), ""); !errors.Is(err, flowauth.ErrReservedName) {
		t.Errorf("tester with a guest's username: %v, want refused", err)
	}
}

func TestPlainExternalUsername_DelegatedPerson(t *testing.T) {
	d := newDelegation(t)
	guests := flowauth.Namespace{SubjectPrefix: "guest:", GroupsPrefix: "guest:"}
	d.authz.WithExternalNamespaces([]flowauth.Namespace{guests}).WithExternalIssuers(map[string]flowauth.Namespace{otherIss: guests})
	d.setPolicy(`{"flow": [
		{"project": "*", "principals": ["kevin", "alice"], "capabilities": ["agent_control:hold"]},
		{"project": "*", "principals": ["guest:9"], "capabilities": ["agent_control:hold"]}]}`)
	d.people = append(d.people,
		domain.Principal{Kind: "user", Principal: "guest:1", Username: "kevin", Enabled: true},
		domain.Principal{Kind: "user", Principal: "guest:9", Username: "named", Enabled: true},
	)
	for sub, want := range map[string]bool{"1": false, "9": true} {
		id, err := d.authz.delegatedPerson(t.Context(), otherIss, sub)
		if err != nil || id.Subject != "guest:"+sub || id.Username != "" || !id.External {
			t.Fatalf("guest %s = %+v, %v", sub, id, err)
		}
		err = d.authz.Authorize(flowauth.ContextWithIdentity(t.Context(), id), policy.CapAgentControlHold, policy.ProjectRef{Agent: "agt-1"})
		if (err == nil) != want {
			t.Errorf("guest %s holds: %v, want allowed %v", sub, err, want)
		}
	}
	// One name for an internal and an external person: neither gets through.
	d.people = append(d.people, domain.Principal{Kind: "user", Principal: "guest:2", Username: "Alice", Enabled: true})
	_, err := d.authz.delegatedPerson(t.Context(), otherIss, "2")
	wantDenied(t, "external person with alice's name", err)
	_, err = d.authz.delegatedPerson(t.Context(), mainIss, "100")
	wantDenied(t, "alice, whose name an external person has", err)
}

// The same from the signed token to the answer of the HTTP handler.
func TestHTTP_PlainExternalUsernames(t *testing.T) {
	main, testers, hive := newTestIdP(t), newTestIdP(t), newTeamHive(t)
	hive.set(false, map[string][]map[string]string{"team-a": {teamUser("tester:sub-1", "kevin"), teamUser("sub-kaz", "kazw")}})
	policyOf := func(p *policy.Policy) {
		p.Groups = map[string][]string{"admins": {"kazw", "kevin"}}
		p.Flow[0].Principals = append(p.Flow[0].Principals, "kazw", "kevin", "group:admins")
		p.Flow[1].Principals = append(p.Flow[1].Principals, "tester:sub-1")
	}
	external := func(sub, username string) string {
		return testers.token(t, testers.url, "flow-testers", sub, username)
	}

	// Hive knows nobody yet, so only the policy keeps the names apart.
	s := newCrossTeamServer(t, main, testers, hive, policyOf)
	for _, username := range []string{"kevin", "kazw"} {
		s.wantAll("external "+username, external("sub-2", username), "a", http.StatusForbidden)
	}
	s.wantUntouched("a")

	hive.people = []domain.Principal{
		{Kind: "user", Principal: "sub-kaz", Username: "kazw", Enabled: true},
		{Kind: "user", Principal: "tester:sub-1", Username: "kevin", Enabled: true},
	}
	s = newCrossTeamServer(t, main, testers, hive, policyOf)
	kevin := external("sub-1", "kevin")
	if got := s.projects(kevin); !slices.Equal(got, []string{"prj_team_b"}) {
		t.Errorf("kevin sees projects %v, want only prj_team_b", got)
	}
	s.wantAll("kevin on team a", kevin, "a", http.StatusForbidden)
	for name, token := range map[string]string{
		"external as internal":         external("sub-2", "kazw"),
		"external as another external": external("sub-2", "kevin"),
		"internal as external":         main.token(t, main.url, "flow", "sub-x", "kevin"),
	} {
		if code := s.call(token, http.MethodGet, "/v1/projects", nil, nil); code != http.StatusForbidden {
			t.Errorf("%s: GET /v1/projects = %d, want 403", name, code)
		}
	}
	s.wantUntouched("a")
	s.wantAll("kevin on team b", kevin, "b", 0)
	s.wantAll("kazw on team a", main.token(t, main.url, "flow", "sub-kaz", "kazw"), "a", 0)
}
