// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	mainIss  = "https://id.example.com"
	otherIss = "https://login.example.org/" // the slash belongs to it
)

type changingPolicy struct{ p *policy.Policy }

func (c *changingPolicy) Current() *policy.Policy { return c.p }

// delegation is a Flow that trusts two issuers, with one work item in each of
// the projects prj_a and prj_b and one in none, and the agents agt-1 and agt-2.
type delegation struct {
	*HoldControl
	t      *testing.T
	store  domain.Store
	policy *changingPolicy
	people []domain.Principal
	down   bool // Hive's directory
}

// Sharkfin may hold and release, and the same subject, 100, is alice at the
// main issuer and someone else at the other one.
const delegationPolicy = `{
	"groups": {"services": ["grouped"], "guests": ["guest:200"]},
	"flow": [
		{"project": "prj_a", "principals": ["sharkfin", "holder"], "capabilities": ["agent_control:delegate_hold"]},
		{"project": "prj_a", "principals": ["sharkfin"], "capabilities": ["agent_control:delegate_release"]},
		{"project": "agent:agt-1", "principals": ["sharkfin"], "capabilities": ["agent_control:delegate_hold", "agent_control:delegate_release"]},
		{"project": "agent:agt-1", "principals": ["agt-2", "robot"], "capabilities": ["agent_control:delegate_hold"]},
		{"project": "*", "principals": ["legacy", "sharkfin"], "capabilities": ["agent_control:delegate", "agent_control:hold", "agent_control:release"]},
		{"project": "*", "principals": ["star"], "capabilities": ["*"]},
		{"project": "*", "principals": ["everywhere"], "capabilities": ["agent_control:delegate_hold"]},
		{"project": "alpha", "principals": ["byname"], "capabilities": ["agent_control:delegate_hold"]},
		{"project": "prj_a", "principals": ["group:services", "pre*", "team:ops"], "capabilities": ["agent_control:delegate_hold"]},
		{"project": "*", "principals": ["alice", "twin", "100x"], "capabilities": ["agent_control:hold", "agent_control:release"]},
		{"project": "alpha", "principals": ["guest:100"], "capabilities": ["agent_control:hold"]},
		{"project": "*", "principals": ["group:guests"], "capabilities": ["agent_control:hold", "agent_control:release"]},
		{"project": "*", "principals": ["guest:*"], "capabilities": ["agent_control:hold"]}
	]
}`

func newDelegation(t *testing.T) *delegation {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(workflow.SeedBuiltinTemplates(ctx, store))
	must(store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}))
	for id, name := range map[string]string{"prj_a": "alpha", "prj_b": "beta", "": ""} {
		if id != "" {
			must(store.CreateProject(ctx, &domain.Project{ID: id, Name: name, ChannelName: "#" + name, VocabularyID: "voc_sdlc"}))
		}
		key := strings.TrimPrefix(id, "prj_")
		must(store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: "ins_" + key, TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "team_1", Name: "sdlc" + key, ProjectID: id,
		}))
		must(store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_" + key + "1", InstanceID: "ins_" + key, Title: "x", CurrentStepID: "stp_df_triage", Priority: domain.PriorityNormal}))
	}
	d := &delegation{t: t, store: store, policy: &changingPolicy{}, people: []domain.Principal{
		{Kind: "user", Principal: "100", Username: "alice", Enabled: true},
		{Kind: "user", Principal: "101", Username: "bob", Enabled: true},
		{Kind: "agent", Principal: "agt-1", Username: "helper", Enabled: true},
		{Kind: "agent", Principal: "agt-2", Username: "robot", Enabled: true},
	}}
	d.setPolicy(delegationPolicy)
	services := []string{"sharkfin", "holder", "legacy", "star", "everywhere", "byname", "grouped", "prefixed", "agt-2", "robot", "boot"}
	dir := dirFunc(func(context.Context) ([]domain.Principal, error) {
		if d.down {
			return nil, errors.New("down")
		}
		return slices.Clone(d.people), nil
	})
	names := newReservedNames(services)
	names.setDirectory(dir)
	guests := flowauth.Namespace{SubjectPrefix: "guest:", UsernamePrefix: "g-", GroupsPrefix: "guest:"}
	authz := NewAuthzService(store, d.policy, "boot").WithMainIssuer(mainIss).WithKnownPrincipals(dir, services).
		WithExternalNamespaces([]flowauth.Namespace{guests}).WithExternalIssuers(map[string]flowauth.Namespace{otherIss: guests})
	d.HoldControl = NewHoldControl(workflow.New(store, nil, evaluators.New()), authz, names)
	return d
}

func (d *delegation) setPolicy(doc string) {
	d.t.Helper()
	pol, err := policy.Parse([]byte(doc))
	if err != nil {
		d.t.Fatal(err)
	}
	d.policy.p = pol
}

func viaCert(id *flowauth.Identity) { id.AuthMethod = "mtls" }

func person(issuer, subject string) *flowv1.DelegatedHoldActor {
	return &flowv1.DelegatedHoldActor{ActorIssuer: issuer, ActorSubject: subject}
}

var alice = person(mainIss, "100")

func (d *delegation) hold(ctx context.Context, kind, id string, who *flowv1.DelegatedHoldActor) (*flowv1.Hold, bool, error) {
	return d.CreateDelegated(ctx, &flowv1.CreateDelegatedHoldRequest{TargetKind: kind, TargetId: id, Reason: "looping", Actor: who})
}

func (d *delegation) release(ctx context.Context, h *flowv1.Hold, who *flowv1.DelegatedHoldActor) (*flowv1.Hold, error) {
	return d.ReleaseDelegated(ctx, h.GetHoldId(), &flowv1.ReleaseDelegatedHoldRequest{HoldId: h.GetHoldId(), Generation: h.GetGeneration(), Actor: who})
}

func (d *delegation) mustHold(kind, id string, who *flowv1.DelegatedHoldActor) *flowv1.Hold {
	d.t.Helper()
	h, _, err := d.hold(as("sharkfin", viaCert), kind, id, who)
	if err != nil {
		d.t.Fatalf("hold %s:%s: %v", kind, id, err)
	}
	return h
}

func wantDenied(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("%s: err = %v, want permission denied", what, err)
	}
}

// Contract vectors: delegated-hold-and-release, delegated-additional-issuer.
func TestDelegatedHolds_RecordBothIdentities(t *testing.T) {
	for _, c := range []struct {
		name, kind, id string
		who            *flowv1.DelegatedHoldActor
		local, user    string
	}{
		{"agent for a main issuer person", "agent", "agt-1", alice, "100", "alice"},
		{"worker for a main issuer person", "worker", "wkr_wi_a1", alice, "100", "alice"},
		{"agent for an additional issuer person", "agent", "agt-1", person(otherIss, "200"), "guest:200", ""},
	} {
		for _, via := range []func(*flowauth.Identity){viaCert, viaKey} {
			d := newDelegation(t)
			svc := as("sharkfin", via)
			h, created, err := d.hold(svc, c.kind, c.id, c.who)
			if err != nil || !created {
				t.Fatalf("%s: hold = %v, %v", c.name, created, err)
			}
			rel, err := d.release(svc, h, c.who)
			if err != nil {
				t.Fatalf("%s: release: %v", c.name, err)
			}
			stored, err := d.store.GetHold(t.Context(), h.GetHoldId())
			if err != nil {
				t.Fatal(err)
			}
			want := domain.HoldActor{ID: c.local, Username: c.user, Kind: "user", Subject: c.who.GetActorSubject(), Issuer: c.who.GetActorIssuer()}
			if stored.Actor != want || stored.ReleasedBy != want {
				t.Errorf("%s: stored actor %+v, released by %+v, want %+v", c.name, stored.Actor, stored.ReleasedBy, want)
			}
			if stored.Delegate.Username != "sharkfin" || stored.Delegate.Kind != "service" || stored.ReleasedDelegate != stored.Delegate {
				t.Errorf("%s: delegates %+v and %+v", c.name, stored.Delegate, stored.ReleasedDelegate)
			}
			for _, ref := range []*commonv1.ActorRef{rel.GetActor(), rel.GetReleasedBy()} {
				if ref.GetIssuer() != want.Issuer || ref.GetSubject() != want.Subject {
					t.Errorf("%s: answered actor %v", c.name, ref)
				}
			}
			events, err := d.store.ListAuditEventsFiltered(t.Context(), domain.AuditFilter{})
			if err != nil {
				t.Fatal(err)
			}
			audited := 0
			for _, e := range events {
				if e.Type != domain.AuditEventHoldCreated && e.Type != domain.AuditEventHoldReleased {
					continue
				}
				var p struct{ Actor, Delegate domain.HoldActor }
				if err := json.Unmarshal(e.Payload, &p); err != nil || p.Actor != want || p.Delegate != stored.Delegate {
					t.Errorf("%s: %s audited %+v (%v)", c.name, e.Type, p, err)
				}
				audited++
			}
			if audited != 2 {
				t.Errorf("%s: %d audit events, want 2", c.name, audited)
			}
		}
	}
}

// Contract vectors: delegated-rights-per-operation.
func TestDelegatedHolds_OnlyExactServices(t *testing.T) {
	d := newDelegation(t)
	h := d.mustHold("worker", "wkr_wi_a1", alice)
	for name, ctx := range map[string]context.Context{
		"legacy capability":          as("legacy", viaCert),
		"wildcard capability":        as("star", viaCert),
		"rule for all projects":      as("everywhere", viaCert),
		"rule for a project name":    as("byname", viaCert),
		"group":                      as("grouped", viaCert),
		"prefix":                     as("prefixed", viaCert),
		"bootstrap admin":            as("boot", viaCert),
		"agent with a certificate":   as("agt-2", viaCert),
		"agent's name":               as("robot", viaCert),
		"certificate of no service":  as("stranger", viaCert),
		"other spelling":             as("Sharkfin", viaCert),
		"token with a service name":  as("sharkfin", asAgent),
		"person's token":             as("sharkfin"),
		"key of an outside person":   as("sharkfin", viaKey, func(id *flowauth.Identity) { id.External = true }),
		"key for refs only":          as("sharkfin", viaKey, func(id *flowauth.Identity) { id.RestrictedScope = flowauth.RestrictedScopeRefs }),
		"service's name as username": as("sharkfin", viaCert, func(id *flowauth.Identity) { id.Subject = "x" }),
		"person":                     as("alice"),
		"anonymous":                  context.Background(),
	} {
		for _, target := range [][2]string{{"worker", "wkr_wi_a1"}, {"agent", "agt-1"}} {
			_, _, err := d.hold(ctx, target[0], target[1], alice)
			wantDenied(t, name+" holds "+target[0], err)
		}
		_, err := d.release(ctx, h, alice)
		wantDenied(t, name+" releases", err)
	}
	// One operation doesn't include the other.
	if _, _, err := d.hold(as("holder", viaCert), "worker", "wkr_wi_a1", alice); err != nil {
		t.Errorf("hold-only delegate can't hold: %v", err)
	}
	_, err := d.release(as("holder", viaCert), h, alice)
	wantDenied(t, "hold-only delegate releases", err)

	// Without a policy nobody delegates.
	d.policy.p = nil
	_, _, err = d.hold(as("sharkfin", viaCert), "worker", "wkr_wi_a1", alice)
	wantDenied(t, "no policy", err)
}

func TestDelegatedHolds_ExactTargets(t *testing.T) {
	d := newDelegation(t)
	svc := as("sharkfin", viaCert)
	for name, target := range map[string][2]string{
		"other project":            {"worker", "wkr_wi_b1"},
		"item without a project":   {"worker", "wkr_wi_1"},
		"unknown item":             {"worker", "wkr_wi_none"},
		"other agent":              {"agent", "agt-2"},
		"agent's name, not its ID": {"agent", "helper"},
		"other spelling":           {"agent", "AGT-1"},
		"unknown agent":            {"agent", "agt-9"},
		"a person":                 {"agent", "100"},
	} {
		_, _, err := d.hold(svc, target[0], target[1], alice)
		wantDenied(t, name, err)
	}
	d.people = append(d.people, domain.Principal{Kind: "agent", Principal: "agt-7", Username: "agt-1", Enabled: true})
	_, _, err := d.hold(svc, "agent", "agt-1", alice)
	wantDenied(t, "another agent has the ID as its name", err)

	// The release looks at the stored target as it is now.
	d = newDelegation(t)
	direct, _, err := d.Create(as("alice"), &flowv1.CreateHoldRequest{TargetKind: "worker", TargetId: "wkr_wi_b1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.release(svc, direct, alice)
	wantDenied(t, "release in another project", err)
}

// Contract vectors: delegated-actor-required, delegated-agent-issuer, delegated-issuer-exact,
// delegated-subject-raw, delegated-actor-ambiguous.
func TestDelegatedHolds_ExactPeople(t *testing.T) {
	d := newDelegation(t)
	d.people = append(d.people,
		domain.Principal{Kind: "user", Principal: "300", Username: "twin", Enabled: true},
		domain.Principal{Kind: "user", Principal: "301", Username: "Twin", Enabled: true},
		domain.Principal{Kind: "user", Principal: "100x", Username: "off"},
		domain.Principal{Kind: "user", Principal: "302", Username: "g-dave", Enabled: true},
		domain.Principal{Kind: "user", Principal: "guest:300", Username: "alice", Enabled: true},
	)
	svc := as("sharkfin", viaCert)
	for name, who := range map[string]*flowv1.DelegatedHoldActor{
		"untrusted issuer":                person("https://evil.example.com", "100"),
		"main issuer with a slash":        person(mainIss+"/", "100"),
		"other issuer without its slash":  person(strings.TrimSuffix(otherIss, "/"), "200"),
		"issuer in capitals":              person(strings.ToUpper(mainIss), "100"),
		"issuer of agents":                person(flowauth.AgentIssuer, "agt-1"),
		"username as the subject":         person(mainIss, "alice"),
		"subject with a space":            person(mainIss, "100 "),
		"namespaced subject":              person(mainIss, "guest:200"),
		"namespaced subject, its issuer":  person(otherIss, "guest:200"),
		"agent as the subject":            person(mainIss, "agt-1"),
		"unknown person":                  person(mainIss, "999"),
		"two people with one name":        person(mainIss, "300"),
		"disabled person":                 person(mainIss, "100x"),
		"name of the other issuer":        person(mainIss, "302"),
		"person without the right":        person(mainIss, "101"),
		"only a prefix rule names them":   person(otherIss, "999"),
		"right from the other's username": person(otherIss, "alice"),
	} {
		_, _, err := d.hold(svc, "agent", "agt-1", who)
		wantDenied(t, name, err)
	}
	// The directory can't give an outside person an inside name, and so its rights.
	_, err := d.authz.delegatedPerson(t.Context(), otherIss, "300")
	wantDenied(t, "outside person with the name of someone else", err)
	d.people[len(d.people)-1].Username = "inside"
	if id, err := d.authz.delegatedPerson(t.Context(), otherIss, "300"); err != nil || id.Subject != "guest:300" || id.Username != "" || !id.External {
		t.Errorf("outside person with an inside name = %+v, %v", id, err)
	}

	d = newDelegation(t)
	d.people = append(d.people, domain.Principal{Kind: "user", Principal: "100", Username: "alice2", Enabled: true})
	_, _, err = d.hold(svc, "agent", "agt-1", alice)
	wantDenied(t, "two entries for one subject", err)

	for name, who := range map[string]*flowv1.DelegatedHoldActor{
		"no actor": nil, "no issuer": person("", "100"), "no subject": person(mainIss, ""),
	} {
		if _, _, err := d.hold(svc, "agent", "agt-1", who); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}

	d = newDelegation(t)
	d.mustHold("agent", "agt-1", alice) // reads the agents
	d.down = true
	if _, _, err := d.hold(svc, "agent", "agt-1", alice); !errors.Is(err, errHoldCallerUnknown) {
		t.Errorf("without a directory: %v, want caller unknown", err)
	}
}

// The same subject at two trusted issuers is two people with their own rights.
// Contract vectors: delegated-issuer-collision.
func TestDelegatedHolds_SameSubjectTwoIssuers(t *testing.T) {
	d := newDelegation(t)
	svc := as("sharkfin", viaCert)
	guest := person(otherIss, "100") // may hold in alpha, not release
	h := d.mustHold("worker", "wkr_wi_a1", guest)
	if h.GetActor().GetIssuer() != otherIss || h.GetActor().GetId() != "guest:100" {
		t.Errorf("actor = %v", h.GetActor())
	}
	_, err := d.release(svc, h, guest)
	wantDenied(t, "guest releases", err)
	// Nor is a subject at the other issuer an agent of this fort.
	d.setPolicy(strings.Replace(delegationPolicy, `"guest:100"`, `"guest:100", "guest:agt-2"`, 1))
	if again, created, err := d.hold(svc, "worker", "wkr_wi_a1", person(otherIss, "agt-2")); err != nil || created || again.GetHoldId() != h.GetHoldId() {
		t.Errorf("person whose subject looks like an agent: %v, %v", created, err)
	}
	if _, err := d.release(svc, h, alice); err != nil {
		t.Errorf("alice releases: %v", err)
	}
}

// Contract vectors: delegated-rights-withdrawn-before-retry, delegated-hold-already-open.
func TestDelegatedHolds_RetriesCheckAgain(t *testing.T) {
	svc := as("sharkfin", viaCert)
	for name, without := range map[string]string{
		"delegate's right": `{"project": "agent:agt-1", "principals": ["sharkfin"], "capabilities": ["agent_control:delegate_hold", "agent_control:delegate_release"]},`,
		"person's right":   `{"project": "*", "principals": ["alice", "twin", "100x"], "capabilities": ["agent_control:hold", "agent_control:release"]},`,
	} {
		d := newDelegation(t)
		h := d.mustHold("agent", "agt-1", alice)
		again, created, err := d.hold(svc, "agent", "agt-1", person(otherIss, "200"))
		if err != nil || created || again.GetHoldId() != h.GetHoldId() || again.GetActor().GetIssuer() != mainIss {
			t.Fatalf("second hold = %v, %v, %v; want the first one unchanged", again, created, err)
		}
		if !strings.Contains(delegationPolicy, without) {
			t.Fatalf("no rule %s", without)
		}
		d.setPolicy(strings.Replace(delegationPolicy, without, "", 1))
		_, _, err = d.hold(svc, "agent", "agt-1", alice)
		wantDenied(t, "hold again without the "+name, err)
		_, err = d.release(svc, h, alice)
		wantDenied(t, "release without the "+name, err)
		if now, _ := d.store.GetHold(t.Context(), h.GetHoldId()); !now.Open() {
			t.Errorf("%s: the refused release released", name)
		}
	}
}

// Contract vectors: delegated-release-hold-id-mismatch, delegated-release-stale-generation.
func TestDelegatedHolds_ReleaseMatchesHold(t *testing.T) {
	d := newDelegation(t)
	svc := as("sharkfin", viaCert)
	h := d.mustHold("agent", "agt-1", alice)
	other := d.mustHold("worker", "wkr_wi_a1", alice)
	for name, req := range map[string]*flowv1.ReleaseDelegatedHoldRequest{
		"other hold in the body": {HoldId: other.GetHoldId(), Generation: 1, Actor: alice},
		"no hold in the body":    {Generation: 1, Actor: alice},
		"no generation":          {HoldId: h.GetHoldId(), Actor: alice},
		"no actor":               {HoldId: h.GetHoldId(), Generation: 1},
	} {
		if _, err := d.ReleaseDelegated(svc, h.GetHoldId(), req); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}
	_, err := d.ReleaseDelegated(svc, h.GetHoldId(), &flowv1.ReleaseDelegatedHoldRequest{HoldId: h.GetHoldId(), Generation: 2, Actor: alice})
	if c := holdConflictProto(err); c.GetCode() != domain.HoldConflictStaleGeneration {
		t.Errorf("stale generation: %v", err)
	}
	for _, id := range []string{h.GetHoldId(), other.GetHoldId()} {
		if now, _ := d.store.GetHold(t.Context(), id); !now.Open() {
			t.Errorf("hold %s was released", id)
		}
	}
}

// The older requests and MCP refuse every service, whatever they name.
// Contract vectors: delegated-legacy-refused, direct-hold-unchanged.
func TestDelegatedHolds_LegacyRequestsRefused(t *testing.T) {
	d := newDelegation(t)
	h := d.mustHold("agent", "agt-1", alice)
	iss := mainIss
	mux := http.NewServeMux()
	registerHoldRoutes(mux, d.HoldControl)
	for _, ref := range []*commonv1.ActorRef{nil, {Username: "alice", Kind: "user"}, {Id: "100", Subject: "100", Issuer: &iss}} {
		for _, who := range []string{"sharkfin", "legacy"} {
			_, _, err := d.Create(as(who, viaCert), &flowv1.CreateHoldRequest{TargetKind: "worker", TargetId: "wkr_wi_a1", Actor: ref})
			wantDenied(t, who+" creates", err)
			_, err = d.Release(as(who, viaKey), h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1, Actor: ref})
			wantDenied(t, who+" releases", err)
		}
	}
	for path, body := range map[string]string{
		"/v1/holds": `{"target_kind":"agent","target_id":"agt-1","actor":{"username":"alice"}}`,
		"/v1/holds/" + h.GetHoldId() + "/release": `{"generation":1,"actor":{"username":"alice"}}`,
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(as("sharkfin", viaCert), http.MethodPost, path, strings.NewReader(body)))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s, want 403", path, w.Code, w.Body)
		}
	}
	// A person's own hold gets no issuer.
	direct, _, err := d.Create(as("alice", func(id *flowauth.Identity) { id.Issuer = mainIss }), &flowv1.CreateHoldRequest{TargetKind: "worker", TargetId: "wkr_wi_a1"})
	if err != nil || direct.GetActor().Issuer != nil {
		t.Errorf("direct hold = %v, %v", direct, err)
	}
}

// A record without an issuer never gets a guessed one.
// Contract vectors: delegated-hold-already-open-older-record, delegated-older-record-keeps-no-issuer.
func TestDelegatedHolds_OlderRecords(t *testing.T) {
	d := newDelegation(t)
	svc := as("sharkfin", viaCert)
	old := domain.HoldActor{ID: "100", Username: "alice", Kind: "user", Subject: "100"}
	now := time.Now()
	if _, _, err := d.store.CreateHold(t.Context(), &domain.Hold{
		ID: "hld_old", TargetKind: "agent", TargetID: "agt-1", State: domain.HoldAccepted, Actor: old, Origin: domain.HoldOriginFlow, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	h, created, err := d.hold(svc, "agent", "agt-1", alice)
	if err != nil || created || h.GetHoldId() != "hld_old" || h.GetActor().Issuer != nil || h.GetDelegate() != nil {
		t.Fatalf("hold on an older one = %v, %v, %v; want it unchanged", h, created, err)
	}
	rel, err := d.release(svc, h, alice)
	if err != nil || rel.GetActor().Issuer != nil || rel.GetReleasedBy().GetIssuer() != mainIss {
		t.Fatalf("release = %v, %v; want an issuer for released_by only", rel, err)
	}
	if stored, err := d.store.GetHold(t.Context(), "hld_old"); err != nil || stored.Actor != old {
		t.Errorf("stored actor = %+v, %v; want %+v", stored.Actor, err, old)
	}
}
