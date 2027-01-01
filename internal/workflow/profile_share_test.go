// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// profileCandidates is a Hive answer with the candidate "<ref>:m" for each
// "<ref>=<credential_share>".
func profileCandidates(t *testing.T, source string, pairs ...[2]string) string {
	t.Helper()
	var cands []map[string]any
	for _, p := range pairs {
		cands = append(cands, map[string]any{"id": p[0] + ":m", "credential_source": source, "credential_share": p[1],
			"allot":   map[string]string{"provider": "p", "account": p[0], "group": "g"},
			"profile": map[string]string{"runtime": "native", "model": "m", "credential_ref": p[0]}})
	}
	b, err := json.Marshal(map[string]any{"agent_id": "agt_1", "strategy": "s", "candidates": cands})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newProfileShareFixture(t *testing.T, runtimeCfg string, pairs ...[2]string) *routingFixture {
	t.Helper()
	f := newRoutingFixture(t, runtimeCfg)
	f.hive.set = profileCandidates(t, "auth_share", pairs...)
	f.svc.workers.limitsResources = true
	f.svc.workers.defaults.Routing.Teams = teamOf("agt_1", "prj_1")
	return f
}

// fakeTeams is Hive's team directory.
type fakeTeams struct {
	teams []domain.DirectoryTeam
	err   error
	hang  bool
	asked atomic.Int32 // the checks of several instances ask at once
}

func (f *fakeTeams) ListTeams(ctx context.Context) ([]domain.DirectoryTeam, error) {
	f.asked.Add(1)
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.teams, f.err
}

func directoryTeam(slug, agent string, projects ...string) domain.DirectoryTeam {
	t := domain.DirectoryTeam{ID: "tm_" + slug, Slug: slug, Members: []domain.DirectoryMember{{Kind: "agent", Principal: agent, Username: agent}}}
	for _, id := range projects {
		t.Projects = append(t.Projects, domain.DirectoryProject{ID: id, Name: "hive-" + id})
	}
	return t
}

// teamOf has one team, with the agent as its member and the projects.
func teamOf(agent string, projects ...string) *fakeTeams {
	return &fakeTeams{teams: []domain.DirectoryTeam{directoryTeam("own", agent, projects...)}}
}

// Without an owner record, what Hive names is mounted as it is, whatever Flow's
// settings would say. With one, or without limits, the settings count.
func TestProfileShare_Mounted(t *testing.T) {
	type daemon = map[string]string
	for name, tc := range map[string]struct {
		instance     string
		daemon       daemon
		parent       string
		own          string // as in ownResources
		hive         string
		want, folder string
		rule         domain.ShareRule
	}{
		"bare":                   {`{}`, nil, "", "", "acct", "acct", "", "implicit_team"},
		"with a parent":          {`{}`, nil, "", "", "p/acct", "p/acct", "p/acct", "implicit_team"},
		"bare beside a parent":   {`{}`, nil, "auth", "", "acct", "acct", "", "implicit_team"},
		"another parent":         {`{}`, nil, "auth", "", "p/acct", "p/acct", "p/acct", "implicit_team"},
		"over a daemon mapping":  {`{}`, daemon{"acct": "tools"}, "", "", "p/acct", "p/acct", "p/acct", "implicit_team"},
		"over an instance's":     {`{"credential_source_shares":{"acct":"tools"}}`, nil, "", "", "acct", "acct", "", "implicit_team"},
		"suppressed":             {`{"credential_source_shares":{"acct":""}}`, nil, "", "", "acct", "", "", ""},
		"owned":                  {`{}`, nil, "", "share:acct", "p/acct", "acct", "", "explicit_owner"},
		"owned, daemon mapping":  {`{}`, daemon{"acct": "tools"}, "", "share:tools", "p/acct", "tools", "", "explicit_owner"},
		"owned, in the parent":   {`{}`, nil, "auth", "share:auth/*", "acct", "auth/acct", "auth/acct", "explicit_owner"},
		"default share, mapped":  {`{}`, daemon{"acct": "base"}, "", "", "p/acct", "base", "", "default_share"},
		"not limited":            {`{"keep_resources_in_scope":false}`, nil, "", "", "p/acct", "acct", "", "unlimited"},
		"not limited, no answer": {`{"keep_resources_in_scope":false}`, nil, "auth", "", "", "auth/acct", "auth/acct", "unlimited"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newProfileShareFixture(t, tc.instance, [2]string{"acct", tc.hive})
			d := &f.svc.workers.defaults
			d.AuthParentShare, d.CredentialSourceShares, d.Shares = tc.parent, tc.daemon, []string{"base"}
			if tc.own != "" {
				f.ownResources(t, tc.own)
			}
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			want, profile := []string{"base"}, ""
			if tc.want != "" && tc.want != "base" {
				want = append(want, tc.want)
			}
			if tc.rule == domain.ShareRuleImplicitTeam {
				profile = tc.want
			}
			if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, want) || s.CredentialShare != tc.folder || s.ProfileShare != profile {
				t.Errorf("shares = %v, credential share %q, profile share %q", s.Shares, s.CredentialShare, s.ProfileShare)
			}
			rules, _ := spawnedPayload(t, f.store, "wi_a")["share_rules"].(map[string]any)
			if got, _ := rules[tc.want].(string); got != string(tc.rule) || len(rules) != len(want) {
				t.Errorf("audited rules = %v, want %s", rules, tc.rule)
			}
		})
	}
}

// Shares that the deploy finds owned are mounted as before, also when a base
// share has the name that Hive uses.
func TestProfileShare_OwnedKeepsBaseShares(t *testing.T) {
	f := newProfileShareFixture(t, `{"routing_shares":["p","p/x","acct"]}`, [2]string{"acct", "p/acct"})
	f.svc.workers.defaults.CredentialSourceShares = map[string]string{"acct": "mapped"}
	f.ownResources(t, "share:p,share:p/x,share:acct,share:mapped")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, []string{"p", "p/x", "acct", "mapped"}) {
		t.Errorf("shares = %v", s.Shares)
	}
}

// The implicit rule needs the routing agent in the team that owns the project,
// and fails closed.
func TestProfileShare_TeamRule(t *testing.T) {
	user := directoryTeam("own", "agt_1", "prj_1")
	user.Members[0].Kind = "user"
	named := directoryTeam("flow-project", "agt_1")
	named.Projects = []domain.DirectoryProject{{ID: "prj_x", Name: "flow-project"}}
	username := directoryTeam("own", "agt_2", "prj_1")
	username.Members[0].Username = "agt_1"
	several := &fakeTeams{teams: []domain.DirectoryTeam{directoryTeam("own", "agt_1", "prj_1"), directoryTeam("b", "agt_1", "prj_1")}}
	for name, tc := range map[string]struct {
		teams  *fakeTeams
		reason string // "" if allowed
	}{
		"member": {teamOf("agt_1", "prj_1"), ""},
		"another team's agent": {&fakeTeams{teams: []domain.DirectoryTeam{directoryTeam("own", "agt_2", "prj_1"), directoryTeam("other", "agt_1", "prj_2")}},
			`agent "agt_1" is not a member of team "own"`},
		"a user of that name":            {&fakeTeams{teams: []domain.DirectoryTeam{user}}, "is not a member"},
		"another agent of that username": {&fakeTeams{teams: []domain.DirectoryTeam{username}}, "is not a member"},
		"no team owns the project":       {teamOf("agt_1"), "has no owning Hive team"},
		"only the names match":           {&fakeTeams{teams: []domain.DirectoryTeam{named}}, "has no owning Hive team"},
		"several teams own it":           {several, "has no single owning Hive team"},
		"lookup failed":                  {&fakeTeams{err: domain.ErrRuntimeUnavailable}, "teams could not be read"},
		"no directory":                   {nil, "not configured"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newProfileShareFixture(t, `{"routing_agent":"agent-of-somebody"}`, [2]string{"a", "p/a"}, [2]string{"b", "p/b"})
			f.svc.workers.defaults.Routing.Teams = nil
			if tc.teams != nil {
				f.svc.workers.defaults.Routing.Teams = tc.teams
			}
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			if started := len(f.ll.attempts) > 0; started != (tc.reason == "") {
				t.Errorf("started: %v", started)
			}
			if tc.teams != nil && tc.teams.asked.Load() != 1 {
				t.Errorf("Hive was asked %d times for one start", tc.teams.asked.Load())
			}
			inst, err := f.store.GetInstance(context.Background(), "ins_wk")
			if err != nil {
				t.Fatal(err)
			}
			report, err := f.svc.CheckWorkerResources(context.Background(), []*domain.WorkflowInstance{inst})
			if err != nil {
				t.Fatal(err)
			}
			refused := slices.DeleteFunc(report.Refused, func(u WorkerResourceUse) bool { return u.Reason == "" })
			if tc.reason == "" {
				if len(report.Implicit) != 2 || len(refused) != 0 {
					t.Errorf("report = %+v", report)
				}
			} else if len(report.Implicit) != 0 || len(refused) != 2 || !strings.Contains(refused[0].Reason, tc.reason) {
				t.Errorf("report = %+v, want %q", report, tc.reason)
			}

			// An explicit owner needs no team.
			f.ownResources(t, "share:a")
			f.startWith(t, "wi_b", "", `{"combine_repo":"flow"}`)
			if tc.reason != "" {
				if s := f.spec(t, "wi_b"); !slices.Contains(s.Shares, "a") || s.ProfileShare != "" {
					t.Errorf("owned: shares = %v", s.Shares)
				}
			}
		})
	}
}

// A removed member loses the share with the next start.
func TestProfileShare_TeamIsAskedAtEachStart(t *testing.T) {
	f := newProfileShareFixture(t, `{}`, [2]string{"a", "p/a"})
	teams := teamOf("agt_1", "prj_1")
	f.svc.workers.defaults.Routing.Teams = teams
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	teams.teams[0].Members = nil
	f.startWith(t, "wi_b", "", `{"combine_repo":"flow"}`)
	if len(f.ll.attempts) != 1 || f.info(t, "wi_b").State != "spawn_failed" {
		t.Errorf("attempts = %v, wi_b = %+v", f.ll.attempts, f.info(t, "wi_b"))
	}
}

func TestTeamRule_FailsClosed(t *testing.T) {
	f := newProfileShareFixture(t, `{}`)
	inst := &domain.WorkflowInstance{ID: "ins_x", ProjectID: "prj_1", TeamID: "tm_own"}
	teams := f.svc.workers.defaults.Routing.Teams.(*fakeTeams)
	if err := f.svc.newTeamRule(inst, "").check(context.Background()); err == nil {
		t.Error("allowed without Hive's agent ID")
	}
	if err := f.svc.newTeamRule(&domain.WorkflowInstance{TeamID: "tm_own"}, "agt_1").check(context.Background()); err == nil {
		t.Error("allowed without a project")
	}
	if err := f.svc.newTeamRule(&domain.WorkflowInstance{ProjectID: "prj_gone", TeamID: "tm_own"}, "agt_1").check(context.Background()); err == nil {
		t.Error("allowed for an unknown project")
	}
	teams.hang = true
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := f.svc.newTeamRule(inst, "agt_1").check(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout: %v", err)
	}
}

// The credential of no other account is mounted, whichever name the base shares
// have for it.
func TestProfileShare_OnlyTheChosenOne(t *testing.T) {
	f := newProfileShareFixture(t, `{"routing_shares":["tools","p","p/a","p/c","a","mapped-a","b"]}`, [2]string{"a", "p/a"}, [2]string{"x", "p/x"}, [2]string{"b", "p/b"})
	f.ownResources(t, "share:tools")
	f.svc.workers.defaults.CredentialSourceShares = map[string]string{"x": "mapped-a"}
	f.allot.answer = selectID("b:m")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, []string{"tools", "p/b"}) {
		t.Errorf("shares = %v", s.Shares)
	}
}

func TestProfileShare_BadNamesAreSkipped(t *testing.T) {
	f := newProfileShareFixture(t, `{}`, [2]string{"a", "p/.."}, [2]string{"b", "p/*"}, [2]string{"c", "p/q/c"}, [2]string{"d", "/d"}, [2]string{"e", " e"}, [2]string{"f", "auth"}, [2]string{"ok", "p/ok"})
	f.svc.workers.defaults.AuthParentShare = "auth"
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", f.allot.offered(t), "ok:m")
}

func TestProfileShare_Owners(t *testing.T) {
	for name, tc := range map[string]struct {
		own    string // as in ownResources
		source string
		shares [2]string
		want   []string // the candidates that may be used
		audits int
	}{
		"no records":                     {"", "auth_share", [2]string{"p/a", "b"}, []string{"a:m", "b:m"}, 1},
		"another owner":                  {"!share:p/a", "auth_share", [2]string{"p/a", "p/b"}, []string{"b:m"}, 1},
		"another owner of the bare name": {"!share:a", "auth_share", [2]string{"p/a", "p/b"}, []string{"b:m"}, 1},
		"own bare name":                  {"share:a,!share:b", "auth_share", [2]string{"p/a", "p/b"}, []string{"a:m"}, 0},
		"others own every folder":        {"!share:p/*", "auth_share", [2]string{"p/a", "p/b"}, nil, 0},
		"Hive names none":                {"", "auth_share", [2]string{"", ""}, nil, 0},
		"not an auth share":              {"", "other", [2]string{"a", "b"}, []string{"a:m", "b:m"}, 0}, // mounts none
	} {
		t.Run(name, func(t *testing.T) {
			f := newProfileShareFixture(t, `{}`)
			f.hive.set = profileCandidates(t, tc.source, [2]string{"a", tc.shares[0]}, [2]string{"b", tc.shares[1]})
			if tc.own != "" {
				f.ownResources(t, tc.own)
			}
			for _, item := range []string{"wi_a", "wi_b"} { // the second use is not audited
				f.startWith(t, item, "", `{"combine_repo":"flow"}`)
			}
			if tc.want == nil {
				if info := f.info(t, "wi_a"); info.State != "spawn_failed" || len(f.ll.attempts) != 0 {
					t.Errorf("started: %+v", info)
				}
			} else {
				wantIDs(t, "offered", f.allot.offered(t), tc.want...)
				if s := f.spec(t, "wi_a"); s.Resources == nil {
					t.Fatal("no resources")
				} else if s.ProfileShare != "" && s.Resources.CheckShare(s.ProfileShare) != nil {
					t.Errorf("the launcher would refuse %q", s.ProfileShare)
				}
			}
			if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerShareImplicitlyUsed]; n != tc.audits {
				t.Errorf("%d audit events, want %d", n, tc.audits)
			}
		})
	}
}

// An owner recorded between the choice of the account and the start counts.
func TestProfileShare_OwnersAtTheStart(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, "")
	f.add(t, "ins_a", "prj_a", `{}`)
	spec := domain.WorkerSpec{InstanceID: "ins_a", ProfileShare: "p/acct"}
	if s, err := f.svc.withResources(ctx, spec); err != nil || s.Resources.CheckShare("p/acct") != nil || s.Resources.CheckShare("p/other") == nil {
		t.Errorf("before: %v", err)
	}
	f.own(t, "share:acct=project:prj_b")
	if s, err := f.svc.withResources(ctx, spec); err != nil || s.Resources.CheckShare("p/acct") == nil || s.Resources.ShareRule("p/acct") != "" {
		t.Errorf("after: %v", err)
	}
}

func TestCheckWorkerResources_Implicit(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, "")
	f.svc.workers.defaults.Routing = &RoutingDefaults{Teams: teamOf("agt_1", "prj_a"), Resolver: &fakeResolver{set: profileCandidates(t, "auth_share", [2]string{"x", "p/x"}, [2]string{"y", "p/y"}, [2]string{"z", "z"}, [2]string{"old", ""})}}
	f.own(t, "share:x=instance:ins_a", "share:p/y=project:prj_b", "drive:a-state=instance:ins_a", "drive:a-secrets=instance:ins_a")
	f.add(t, "ins_a", "prj_a", `{"repo":"a"}`)
	instances, err := f.store.ListInstances(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.svc.CheckWorkerResources(ctx, instances)
	if err != nil {
		t.Fatal(err)
	}
	lines := func(list []WorkerResourceUse) (out []string) {
		for _, r := range list {
			out = append(out, fmt.Sprintf("%s %s:%s %s", r.InstanceID, r.Kind, r.Name, r.Source))
		}
		return out
	}
	wantIDs(t, "implicit", lines(report.Implicit), "ins_a share:z candidate z:m")
	wantIDs(t, "refused", lines(report.Refused), "ins_a share:y candidate y:m", "ins_a share:old candidate old:m")

	// The dry run says the same, and needs the project for it.
	inst, err := f.store.GetInstance(ctx, "ins_a")
	if err != nil {
		t.Fatal(err)
	}
	snap := WorkerResourceSnapshot{Instances: []*domain.WorkflowInstance{inst}, Templates: map[string]*domain.WorkflowTemplate{}, Imported: true}
	snap.Templates[inst.TemplateID], _ = f.store.GetTemplate(ctx, inst.TemplateID)
	snap.Resources, _ = f.store.ListWorkerResources(ctx)
	for projects, want := range map[string][]string{"prj_a": {"ins_a share:z candidate z:m"}, "prj_b": nil} {
		snap.Projects = map[string]*domain.Project{projects: {ID: projects}}
		dry, _, err := DryRunWorkerResources(ctx, snap, f.l, f.svc.workers.defaults)
		if err != nil {
			t.Fatal(err)
		}
		wantIDs(t, "implicit in the dry run with "+projects, lines(dry.Implicit), want...)
	}
}
