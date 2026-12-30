// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

func mustParse(t *testing.T, doc string) *Policy {
	t.Helper()
	p, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// describe writes a decision as "name: kind rule matched permission scope; ...".
func describe(d *policyv1.EvalDecision) string {
	var sources []string
	for _, s := range d.GetSources() {
		text := strings.Join([]string{s.GetKind(), s.GetRule(), s.GetMatchedPrincipal(), s.GetGrant().GetPermission()}, " ")
		for _, key := range sortedKeys(s.GetGrant().GetScope()) {
			text += " " + key + "=" + s.GetGrant().GetScope()[key]
		}
		sources = append(sources, text)
	}
	return d.GetPrincipal() + ": " + strings.Join(sources, "; ") + d.GetDeniedReason()
}

func TestEvaluator(t *testing.T) {
	p := mustParse(t, `{"groups": {"admin": ["alice"], "devs": ["dev", "id-bob"]}, "flow": [
		{"id": "root", "project": "*", "principals": ["group:admin", "carol"], "capabilities": ["*"]},
		{"id": "alpha", "project": "alpha", "principals": ["group:devs", "dev"], "capabilities": ["*", "work_item:write"]},
		{"project": "alpha", "instances": ["ins_1", "ins_2"], "principals": ["guest"], "capabilities": ["work_item:write"]},
		{"id": "own", "project": "self", "principals": ["*"], "capabilities": ["agent:read"]},
		{"id": "bots", "project": "*", "principals": ["ci-*", "team:ops"], "capabilities": ["template:read"]},
		{"id": "open", "project": "*", "principals": ["*"], "capabilities": ["vocabulary:read"]},
		{"id": "useless", "project": "alpha", "principals": ["guest"], "capabilities": ["template:read"]}
	]}`)
	people := &People{}
	people.Add("bob", Credential{Subject: "id-bob", Username: "bob"})
	people.Add("ci-1", Credential{Subject: "ci-1", Username: "ci-1"})
	people.Add("keyed", Credential{Subject: "keyed", Username: "keyed", Groups: []string{" devs "}, Project: "beta"})
	alpha, beta := ProjectRef{ID: "prj_a", Name: "alpha"}, ProjectRef{ID: "prj_b", Name: "beta"}
	eval := func(target ProjectRef, anywhere bool) *Evaluator {
		return NewEvaluator(p, EvalOptions{
			People: people, Bootstrap: []string{"kaz"}, Target: target, Anywhere: anywhere,
			ProjectOf: func(c Credential) ProjectRef {
				if c.Project == "beta" {
					return beta
				}
				return ProjectRef{}
			},
		})
	}
	const (
		admins = "alice: super_admin root group:admin *|"
		carol  = "carol: rule root carol *|"
		kaz    = "kaz: bootstrap  kaz *"
	)
	inAlpha := alpha
	inAlpha.Instance = InstanceRef{ID: "ins_2"}
	for _, c := range []struct {
		name, capability string
		target           ProjectRef
		anywhere         bool
		want             string
	}{
		{"every source, write includes transition", CapWorkItemTransition, alpha, false, admins +
			"bob: rule alpha group:devs flow:work_item:transition project=alpha; rule alpha group:devs flow:work_item:write project=alpha|" + carol +
			"dev: rule alpha group:devs flow:work_item:transition project=alpha; rule alpha dev flow:work_item:transition project=alpha; " +
			"rule alpha group:devs flow:work_item:write project=alpha; rule alpha dev flow:work_item:write project=alpha|" + kaz +
			"|keyed: rule alpha group:devs flow:work_item:transition project=alpha; rule alpha group:devs flow:work_item:write project=alpha"},
		{"a resource without the project", CapWorkItemTransition, ProjectRef{}, false, admins + carol + kaz},
		{"one instance", CapInstanceRead, inAlpha, false, admins + "bob: rule alpha group:devs flow:instance:read project=alpha|" + carol +
			"dev: rule alpha group:devs flow:instance:read project=alpha; rule alpha dev flow:instance:read project=alpha|" + kaz +
			"|keyed: rule alpha group:devs flow:instance:read project=alpha"},
		{"self", "agent:read", beta, false, admins + carol + kaz + "|keyed: rule own * flow:agent:read project=self"},
		{"prefix, team, and a scope that never applies", "template:read", alpha, false, admins + carol +
			"ci-*: rule bots ci-* flow:template:read|ci-1: rule bots ci-* flow:template:read|" + kaz + "|team:ops: rule bots team:ops flow:template:read"},
		{"the same anywhere", "template:read", ProjectRef{}, true, admins + carol +
			"ci-*: rule bots ci-* flow:template:read|ci-1: rule bots ci-* flow:template:read|" + kaz + "|team:ops: rule bots team:ops flow:template:read"},
		{"everyone is *", "vocabulary:read", ProjectRef{}, false, "*: rule open * flow:vocabulary:read|" +
			"alice: super_admin root group:admin *; rule open * flow:vocabulary:read|carol: rule root carol *; rule open * flow:vocabulary:read|" +
			kaz + "; rule open * flow:vocabulary:read"},
		{"privileged is not in a scoped *", "audit:read", ProjectRef{}, true, admins + carol + kaz},
	} {
		var got []string
		for _, d := range eval(c.target, c.anywhere).WhoMay(c.capability, "") {
			got = append(got, describe(d))
		}
		if s := strings.Join(got, "|"); s != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, s, c.want)
		}
	}

	guest := func(target ProjectRef, anywhere bool) string {
		return describe(eval(target, anywhere).May("guest", CapWorkItemWrite))
	}
	const one, two = "rule rules[2] guest flow:work_item:write instance=ins_1 project=alpha", "rule rules[2] guest flow:work_item:write instance=ins_2 project=alpha"
	if got := guest(inAlpha, false); got != "guest: "+two {
		t.Errorf("one instance: %s", got)
	}
	if got := guest(ProjectRef{}, true); got != "guest: "+one+"; "+two {
		t.Errorf("anywhere: %s", got)
	}
	if got := guest(alpha, false); got != "guest: no_grant" {
		t.Errorf("without the instance: %s", got)
	}
	if got := describe(eval(alpha, false).May("nobody", "template:read")); got != "nobody: team_membership_unknown" {
		t.Errorf("unknown team: %s", got)
	}
	if got := describe(eval(alpha, false).May("id-bob", "project:read")); got != "id-bob: rule alpha group:devs flow:project:read project=alpha" {
		t.Errorf("by subject: %s", got)
	}
	if got := eval(alpha, false).WhoMay("project:read", "AR"); len(got) != 1 || got[0].GetPrincipal() != "carol" {
		t.Errorf("query: %v", got)
	}
	if got := eval(alpha, false).Everything("guest"); len(got) != len(SharedCapabilities().GetCapabilities()) {
		t.Errorf("everything has %d decisions", len(got))
	}
}

// Without a policy checks are skipped, except those that need one.
func TestEvaluatorWithoutPolicy(t *testing.T) {
	e := NewEvaluator(nil, EvalOptions{})
	if got := e.WhoMay("project:read", ""); len(got) != 1 || describe(got[0]) != "*: no_policy  * *" {
		t.Errorf("project:read = %v", got)
	}
	if got := describe(e.May("x", CapWorkerTraceRead)); got != "x: no_policy" || len(e.WhoMay(CapWorkerTraceRead, "")) != 0 {
		t.Errorf("worker_trace:read = %s", got)
	}
}

// Eval answers explicit-only permissions like others. Before one is added,
// Rule.gives and bootstrap admins must stop giving it.
func TestNoExplicitOnlyCapability(t *testing.T) {
	for _, c := range SharedCapabilities().GetCapabilities() {
		if c.GetExplicitOnly() {
			t.Errorf("%s is explicit-only, but \"*\" gives it", c.GetName())
		}
	}
}

// Eval and the checks must agree on every answer.
func TestEvaluatorAgreesWithCan(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	pick := func(list ...string) string { return list[rng.IntN(len(list))] }
	some := func(list ...string) []string {
		out := []string{pick(list...)}
		for rng.IntN(2) == 0 {
			out = append(out, pick(list...))
		}
		return out
	}
	names := []string{"ann", "ben", "ci-1", "ci-2", "id-ann"}
	refs := []ProjectRef{{}, {ID: "prj_a", Name: "app-a"}, {ID: "prj_b", Name: "b"}, {ID: "prj_a", Name: "app-a", Instance: InstanceRef{ID: "ins_1", Key: "one"}}, {Team: "tm_a"}}
	var caps []string
	for _, c := range sharedCapabilities {
		caps = append(caps, c.capability)
	}
	allowed := 0
	for range 30000 {
		p := &Policy{Groups: map[string][]string{"g": some(names...), "admin": some(names...)}}
		for range 1 + rng.IntN(4) {
			r := Rule{Project: pick("*", "self", "app-*", "prj_b", "b", "team:tm_a"), Principals: some(append(names, "*", "ci-*", "group:g", "group:admin", "group:tok")...), Capabilities: some(append(caps, "*", "*", "*")...)}
			if rng.IntN(4) == 0 {
				r.Instances, r.Capabilities = some("ins_1", "one", "ins_9"), some(instanceCapabilities()...)
			}
			if !r.everyProject() { // refused by Validate
				r.Capabilities = slices.DeleteFunc(r.Capabilities, globalOnly)
				if len(r.Capabilities) == 0 {
					r.Capabilities = []string{"*"}
				}
			}
			p.Flow = append(p.Flow, r)
		}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		c := Credential{Subject: pick(names...), Username: pick(names...), Groups: []string{pick("", "tok")}}
		own, target, capability := refs[rng.IntN(3)], refs[rng.IntN(len(refs))], pick(caps...)
		people := &People{}
		people.Add("who", c)
		opts := EvalOptions{People: people, Target: target, ProjectOf: func(Credential) ProjectRef { return own }}

		target = target.seenBy(capability)
		want := p.Can(c.Subject, c.Username, c.Groups, capability, target, own)
		d := NewEvaluator(p, opts).May("who", capability)
		if d.GetAllowed() != want {
			t.Fatalf("%s for %+v from %+v on %+v: eval %v, Can %v\n%+v", capability, c, own, target, d, want, p)
		}
		if want {
			allowed++
		}
		if !sharedByCapability[capability].byProject {
			continue
		}
		opts.Anywhere = true
		if got, want := NewEvaluator(p, opts).May("who", capability).GetAllowed(), p.CanAnywhere(c.Subject, c.Username, c.Groups, capability, own); got != want {
			t.Fatalf("%s anywhere for %+v from %+v: eval %v, CanAnywhere %v\n%+v", capability, c, own, got, want, p)
		}
	}
	if allowed < 1000 {
		t.Errorf("only %d checks were allowed", allowed)
	}
}

func TestWhoMayWithManyPrincipals(t *testing.T) {
	const n = 5000
	p := &Policy{Groups: map[string][]string{}}
	people := &People{}
	for i := range n {
		name := fmt.Sprintf("agent-%04d", i)
		people.Add(name, Credential{Subject: "id-" + name, Username: name})
		group := fmt.Sprintf("team-%d", i%200)
		p.Groups[group] = append(p.Groups[group], name)
	}
	for g := range 200 {
		p.Flow = append(p.Flow, Rule{Project: "*", Principals: []string{fmt.Sprintf("group:team-%d", g)}, Capabilities: []string{CapWorkItemRead}})
	}
	// The race detector on a shared CI runner has taken more than 5 seconds.
	budget := 5 * time.Second
	if raceEnabled {
		budget = 15 * time.Second
	}
	start := time.Now()
	got := NewEvaluator(p, EvalOptions{People: people}).WhoMay(CapWorkItemRead, "")
	if took := time.Since(start); len(got) != n || took > budget {
		t.Errorf("%d principals in %s, want %d within %s", len(got), took, n, budget)
	} else {
		t.Logf("%d principals in %s", n, took)
	}
	if !slices.IsSortedFunc(got, func(a, b *policyv1.EvalDecision) int { return strings.Compare(a.GetPrincipal(), b.GetPrincipal()) }) {
		t.Error("not sorted")
	}
}
