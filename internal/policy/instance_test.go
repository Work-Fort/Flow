// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func instanceRule(instances []string, caps ...string) Rule {
	return Rule{ID: "r", Project: "flow", Instances: instances, Principals: []string{"bob"}, Capabilities: caps}
}

func TestRuleInstances(t *testing.T) {
	flow := ProjectRef{ID: "prj_1", Name: "flow"}
	a := flow.In(&domain.WorkflowInstance{ID: "ins_a", Key: "feedback"})
	b := flow.In(&domain.WorkflowInstance{ID: "ins_b", Key: "internal"})
	other := ProjectRef{ID: "prj_2", Name: "other"}.In(&domain.WorkflowInstance{ID: "ins_a", Key: "feedback"})
	all := []string{CapInstanceRead, CapWorkItemRead, CapWorkItemWrite}

	for _, c := range []struct {
		name   string
		rule   Rule
		cap    string
		target ProjectRef
		want   bool
	}{
		{"by ID", instanceRule([]string{"ins_a"}, all...), CapWorkItemRead, a, true},
		{"by key", instanceRule([]string{"feedback"}, all...), CapWorkItemRead, a, true},
		{"one of several", instanceRule([]string{"ins_x", "feedback"}, all...), CapInstanceRead, a, true},
		{"another instance of the project", instanceRule([]string{"ins_a", "feedback"}, all...), CapWorkItemRead, b, false},
		{"the project as a whole", instanceRule([]string{"ins_a"}, all...), CapWorkItemRead, flow, false},
		{"nothing at all", instanceRule([]string{"ins_a"}, all...), CapWorkItemRead, ProjectRef{}, false},
		{"another project", instanceRule([]string{"ins_a"}, all...), CapWorkItemRead, other, false},
		{"write", instanceRule([]string{"ins_a"}, all...), CapWorkItemWrite, a, true},
		{"write does not move items", instanceRule([]string{"ins_a"}, all...), CapWorkItemTransition, a, false},
		{"named transition", instanceRule([]string{"ins_a"}, CapWorkItemTransition), CapWorkItemTransition, a, true},
		{"transition does not create", instanceRule([]string{"ins_a"}, CapWorkItemTransition), CapWorkItemWrite, a, false},
		{"write creates", instanceRule([]string{"ins_a"}, CapWorkItemWrite), CapWorkItemCreate, a, true},
		{"write creates in no other instance", instanceRule([]string{"ins_a"}, CapWorkItemWrite), CapWorkItemCreate, b, false},
		{"create", instanceRule([]string{"ins_a"}, CapWorkItemCreate), CapWorkItemCreate, a, true},
		{"create in another instance", instanceRule([]string{"ins_a"}, CapWorkItemCreate), CapWorkItemCreate, b, false},
		{"create is not write", instanceRule([]string{"ins_a"}, CapWorkItemCreate), CapWorkItemWrite, a, false},
		{"create does not move items", instanceRule([]string{"ins_a"}, CapWorkItemCreate), CapWorkItemTransition, a, false},
		{"create does not read", instanceRule([]string{"ins_a"}, CapWorkItemCreate), CapWorkItemRead, a, false},
		{"transition is not create", instanceRule([]string{"ins_a"}, CapWorkItemTransition), CapWorkItemCreate, a, false},
		{"without instances create", instanceRule(nil, CapWorkItemCreate), CapWorkItemCreate, b, true},
		{"without instances create is not write", instanceRule(nil, CapWorkItemCreate), CapWorkItemWrite, a, false},
		{"without instances create does not move items", instanceRule(nil, CapWorkItemCreate), CapWorkItemTransition, a, false},
		{"without instances write creates", instanceRule(nil, CapWorkItemWrite), CapWorkItemCreate, a, true},
		{"without instances transition is not create", instanceRule(nil, CapWorkItemTransition), CapWorkItemCreate, a, false},
		{"without instances write moves items", instanceRule(nil, CapWorkItemWrite), CapWorkItemTransition, a, true},
		{"without instances every instance", instanceRule(nil, all...), CapWorkItemRead, b, true},
		// Such rules are refused when read; they must grant nothing anyway.
		{"star", instanceRule([]string{"ins_a"}, "*"), CapWorkItemRead, a, false},
		{"other capability", instanceRule([]string{"ins_a"}, "instance:write"), "instance:write", a, false},
	} {
		p := &Policy{Flow: []Rule{c.rule}}
		if got := p.Can("bob", "", nil, c.cap, c.target, ProjectRef{}); got != c.want {
			t.Errorf("%s: Can = %v, want %v", c.name, got, c.want)
		}
		if got := p.MayGrant(callerNames{"bob"}, c.cap, c.target); got != c.want {
			t.Errorf("%s: MayGrant = %v, want %v", c.name, got, c.want)
		}
	}

	p := &Policy{Flow: []Rule{instanceRule([]string{"ins_a"}, CapWorkItemWrite)}}
	if !p.CanAnywhere("bob", "", nil, CapWorkItemWrite, ProjectRef{}) || p.CanAnywhere("bob", "", nil, CapWorkItemTransition, ProjectRef{}) {
		t.Error("CanAnywhere: want write and no transition")
	}
	everywhere := instanceRule([]string{"ins_a"}, CapWorkItemRead)
	everywhere.Project = "*"
	p = &Policy{Flow: []Rule{everywhere, instanceRule(nil, CapWorkItemRead)}}
	if p.Can("bob", "", nil, CapWorkItemRead, ProjectRef{}, ProjectRef{}) || !p.Can("bob", "", nil, CapWorkItemRead, other, ProjectRef{}) {
		t.Error("a rule for an instance in every project covers that instance only")
	}
	if got := p.InstanceRules().Flow; len(got) != 1 || got[0].Project != "*" {
		t.Errorf("InstanceRules = %+v", got)
	}
}

func TestRuleInstancesDocument(t *testing.T) {
	doc := func(instances, caps string) string {
		return `{"flow": [{"id": "r", "project": "flow", "instances": ` + instances + `, "principals": ["bob"], "capabilities": ` + caps + `}]}`
	}
	for _, c := range []struct{ instances, caps, err string }{
		{`["ins_a", "feedback"]`, `["work_item:read", "work_item:write", "work_item:transition", "instance:read"]`, ""},
		{`[]`, `["*"]`, ""},
		{`["ins_a"]`, `["work_item:create"]`, ""},
		{`["ins_a"]`, `["*"]`, `cannot grant "*"`},
		{`["ins_a"]`, `["work_item:read", "instance:write"]`, `cannot grant "instance:write"`},
		{`["ins_a"]`, `["policy:read"]`, `cannot grant "policy:read"`},
		{`["feed*"]`, `["work_item:read"]`, "neither an instance ID"},
		{`[""]`, `["work_item:read"]`, "neither an instance ID"},
		{`[" ins_a"]`, `["work_item:read"]`, "neither an instance ID"},
	} {
		p, err := Parse([]byte(doc(c.instances, c.caps)))
		if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("instances %s with %s: %v, want %q", c.instances, c.caps, err, c.err)
		}
		if err != nil {
			continue
		}
		src, err := p.Source()
		if err != nil {
			t.Fatal(err)
		}
		again, err := Parse([]byte(src))
		if err != nil || !slices.Equal(again.Flow[0].Instances, p.Flow[0].Instances) {
			t.Errorf("round trip of %s: %v %v", c.instances, again, err)
		}
	}
}

func TestRuleInstancesShared(t *testing.T) {
	r := instanceRule([]string{"ins_a", "feedback"}, CapWorkItemRead, CapWorkItemWrite)
	r.Project = "*"
	var got []string
	for _, g := range (&Policy{Flow: []Rule{r}}).Shared().GetRules()[0].GetGrants() {
		got = append(got, g.GetPermission()+"@"+g.GetScope()["project"]+"/"+g.GetScope()["instance"])
	}
	want := []string{
		"flow:work_item:read@*/ins_a", "flow:work_item:write@*/ins_a",
		"flow:work_item:read@*/feedback", "flow:work_item:write@*/feedback",
	}
	if !slices.Equal(got, want) {
		t.Errorf("grants = %q, want %q", got, want)
	}
}

// Taking the limit off a rule is a change like any other: a delegated operator
// may not make it to a rule that names a protected principal.
func TestDelegatedChangeOfInstances(t *testing.T) {
	doc := func(instances []string) *Policy {
		return &Policy{
			Groups: map[string][]string{"admin": {"bob"}},
			Flow:   []Rule{instanceRule(instances, CapWorkItemRead)},
		}
	}
	if err := ValidateDelegatedChange(doc([]string{"ins_a"}), doc(nil), nil, Caller{}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("limit of a protected rule removed: %v", err)
	}
}

func TestRunTestsInstance(t *testing.T) {
	p := &Policy{Flow: []Rule{instanceRule([]string{"ins_a"}, CapWorkItemWrite)}}
	for _, c := range []struct{ fields, got, warning string }{
		{`"instance_id":"ins_a","instance":"feedback"`, "allow", ""},
		{`"instance_id":"ins_b","instance":"internal"`, "deny", ""},
		{`"instance":"feedback"`, "deny", "no instance_id"},
		{`"instance_id":"ins_a"`, "allow", ""},
		{`"project_id":""`, "deny", ""},
	} {
		res, err := RunTests(p, []byte(`{"tests":[{"username":"bob","project":"flow","capability":"work_item:write","expect":"allow",`+c.fields+`}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if r := res[0]; r.Got != c.got || (c.warning == "") != (r.Warning == "") || !strings.Contains(r.Warning, c.warning) {
			t.Errorf("%s: got %s, warning %q", c.fields, r.Got, r.Warning)
		}
	}
	if _, err := RunTests(p, []byte(`{"tests":[{"instance_id":"feedback","capability":"work_item:read","expect":"deny"}]}`)); err == nil {
		t.Error("an instance_id that is no ID was accepted")
	}
}
