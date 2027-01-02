// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSharedCapabilitiesDescribeEveryKnownCapability(t *testing.T) {
	resp := SharedCapabilities()
	if resp.GetService() != "flow" {
		t.Errorf("service = %q", resp.GetService())
	}
	var scopes []string
	for _, k := range resp.GetScopeKeys() {
		scopes = append(scopes, k.GetKey())
		if k.GetLabel() == "" || k.GetDescription() == "" || k.GetValueSyntax() == "" {
			t.Errorf("incomplete scope key %v", k)
		}
	}
	if !slices.Equal(scopes, []string{"project", "instance"}) {
		t.Errorf("scope keys = %q", scopes)
	}

	var aliases, privileged, global, byInstance []string
	names := map[string]bool{}
	for _, c := range resp.GetCapabilities() {
		if len(c.GetAliases()) != 1 {
			t.Fatalf("%s has the aliases %q", c.GetName(), c.GetAliases())
		}
		alias := c.GetAliases()[0]
		want := "flow:" + alias
		switch alias {
		case CapRuntimeAgentsWrite:
			want = "flow:runtime_agents:write"
		case CapWebhookReceiveSharkfin:
			want = "flow:webhook_receive:sharkfin"
		case CapWebhookReceiveCombine:
			want = "flow:webhook_receive:combine"
		}
		if c.GetName() != want || strings.Count(want, ":") != 2 || names[want] {
			t.Errorf("name of %s = %q, want %q once", alias, c.GetName(), want)
		}
		names[want] = true
		if c.GetLabel() == "" || c.GetDescription() == "" || c.GetCategory() == "" {
			t.Errorf("incomplete capability %v", c)
		}
		aliases = append(aliases, alias)
		if c.GetPrivileged() {
			privileged = append(privileged, alias)
		}
		switch keys := c.GetScopeKeys(); {
		case len(keys) == 0:
			global = append(global, alias)
		case slices.Equal(keys, []string{"project", "instance"}):
			byInstance = append(byInstance, alias)
		case !slices.Equal(keys, []string{"project"}):
			t.Errorf("%s has the scope keys %q", alias, keys)
		}
	}
	slices.Sort(aliases)
	if want := slices.Sorted(maps.Keys(KnownCapabilities)); !slices.Equal(aliases, want) {
		t.Errorf("capabilities = %q, want %q", aliases, want)
	}
	slices.Sort(privileged)
	if want := []string{
		"agent:schedule", CapAgentWake, CapAgentControlDelegate, CapAgentControlDelegateHold, CapAgentControlDelegateRelease, "audit:read", "bot:manage",
		CapCeremonyDeliver, CapCeremonyLink, CapCeremonyRead, CapCeremonyRequest, "forge:merge", CapPeerIntake, CapPolicyOperate, CapPolicyRead, CapPolicySuperAdmin, CapProviderManage,
		CapProvisioningDelegate, CapProvisioningDelegateCleanup, CapProvisioningDelegateCreate, CapRuntimeAgentsWrite, CapScheduleWrite, CapSettingsRead, CapSettingsWrite, CapUsageRead, CapWakeResourceShare, CapWebhookReceiveCombine, CapWebhookReceiveSharkfin, CapWorkerLeaseRead, CapWorkerTraceRead,
	}; !slices.Equal(privileged, want) {
		t.Errorf("privileged = %q, want %q", privileged, want)
	}
	if want := []string{CapInstanceRead, CapWorkItemRead, CapWorkItemCreate, CapWorkItemWrite, CapWorkItemTransition, CapCeremonyLink, CapPeerIntake}; !slices.Equal(byInstance, want) {
		t.Errorf("by instance = %q, want %q", byInstance, want)
	}
	slices.Sort(global)
	if want := []string{
		CapAgentWake, CapCeremonyDeliver, CapCeremonyRead, CapCeremonyRequest, CapPolicyOperate, CapPolicyRead, CapPolicySuperAdmin, CapProjectProvision, CapProviderManage, CapProviderRead, CapProvisioningDelegate, CapRuntimeAgentsWrite,
		CapSettingsRead, CapSettingsWrite, "template:read", "template:write", CapUsageRead, "vocabulary:read", CapVocabularyWrite,
		CapWakeResourceShare, CapWebhookReceive, CapWebhookReceiveCombine, CapWebhookReceiveSharkfin, CapWorkerLeaseRead,
	}; !slices.Equal(global, want) {
		t.Errorf("without a scope key = %q, want %q", global, want)
	}
}

// "*" gives privileged capabilities only in a rule for all projects.
func TestStarAndPrivilegedCapabilities(t *testing.T) {
	flow := ProjectRef{ID: "prj_1", Name: "flow"}
	set := callerNames{"bob"}
	for _, c := range []struct {
		project    string
		privileged bool
	}{
		{"*", true}, {"flow", false}, {"fl*", false}, {"**", false}, {"prj_1", false}, {"self", false},
	} {
		p := &Policy{Flow: []Rule{{Project: c.project, Principals: []string{"bob"}, Capabilities: []string{"*"}}}}
		for capability := range KnownCapabilities {
			// Acting for someone else has to be named, whatever the project.
			want := (c.privileged || !sharedByCapability[capability].privileged) && !mustBeNamed(capability)
			if got := p.Can("bob", "", nil, capability, flow, flow); got != want {
				t.Errorf("%q: Can(%s) = %v, want %v", c.project, capability, got, want)
			}
			if got := p.CanAnywhere("bob", "", nil, capability, flow); got != want {
				t.Errorf("%q: CanAnywhere(%s) = %v, want %v", c.project, capability, got, want)
			}
			if got := p.MayGrant(set, capability, flow); got != want {
				t.Errorf("%q: MayGrant(%s) = %v, want %v", c.project, capability, got, want)
			}
		}
		// Naming a privileged capability still gives it.
		p.Flow[0].Capabilities = []string{"*", "audit:read"}
		if !p.Can("bob", "", nil, "audit:read", flow, flow) {
			t.Errorf("%q: a named audit:read is not given", c.project)
		}
	}
}

type callerNames []string

func (c callerNames) OwnsName(name string) bool { return slices.Contains(c, name) }
func (callerNames) MayOwnPrefix(string) bool    { return false }
func (callerNames) OwnsGroup(string) bool       { return false }

func TestSharedPolicy(t *testing.T) {
	ordinary := []string{
		"flow:project:read", "flow:project:write", "flow:instance:read", "flow:instance:write",
		"flow:work_item:read", "flow:work_item:create", "flow:work_item:write", "flow:work_item:transition",
		"flow:agent:read", "flow:schedule:read",
		"flow:agent_control:read", "flow:agent_control:hold", "flow:agent_control:release",
	}
	for _, c := range []struct {
		name, project string
		caps, want    []string
	}{
		{"star for all projects stays", "*", []string{"*"}, []string{"*"}},
		{"named for all projects", "*", []string{"policy:read", "runtime:agents:write"}, []string{"flow:policy:read", "flow:runtime_agents:write"}},
		{"star on one project", "flow", []string{"*"}, ordinary},
		{"star on own project", "self", []string{"*"}, ordinary},
		{"star on an ID", "prj_1", []string{"*"}, ordinary},
		{"star on a pattern", "**", []string{"*"}, ordinary},
		{"star and named", "app-*", []string{"audit:read", "*", "project:read"}, append([]string{"flow:audit:read"}, ordinary...)},
	} {
		p := &Policy{Flow: []Rule{{ID: "r", Description: "d", Project: c.project, Principals: []string{"bob"}, Capabilities: c.caps}}}
		r := p.Shared().GetRules()[0]
		if r.GetId() != "r" || r.GetDescription() != "d" || !slices.Equal(r.GetPrincipals(), []string{"bob"}) {
			t.Errorf("%s: rule = %v", c.name, r)
		}
		var got []string
		for _, g := range r.GetGrants() {
			got = append(got, g.GetPermission())
			wantScope := map[string]string{"project": c.project}
			if c.project == "*" {
				wantScope = nil
			}
			if !maps.Equal(g.GetScope(), wantScope) {
				t.Errorf("%s: scope of %s = %v", c.name, g.GetPermission(), g.GetScope())
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: grants = %q, want %q", c.name, got, c.want)
		}
	}

	p := &Policy{Groups: map[string][]string{"b": {"y"}, "a": {"x"}}}
	if g := p.Shared().GetGroups(); len(g) != 2 || g[0].GetName() != "a" || g[1].GetMembers()[0] != "y" {
		t.Errorf("groups = %v", g)
	}
	if s := (*Policy)(nil).Shared(); len(s.GetGroups())+len(s.GetRules()) != 0 {
		t.Errorf("no policy = %v", s)
	}
}

func TestPolicySourceParses(t *testing.T) {
	p := delegationBase()
	p.Flow[0].Description = "a <b> & c"
	source, err := p.Source()
	if err != nil || !strings.Contains(source, "a <b> & c") {
		t.Fatalf("source = %s, %v", source, err)
	}
	back, err := Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	_, _, want, _ := encode(p)
	if _, _, got, _ := encode(back); got != want {
		t.Errorf("the source parses to another policy: %s", source)
	}
	if source, err = (*Policy)(nil).Source(); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(source)); err != nil {
		t.Errorf("source without a policy: %v", err)
	}
}

// The Access editor shows these texts to people, who know the apps by their
// display names and not by their codenames.
func TestSharedCapabilities_NoCodenames(t *testing.T) {
	codename := regexp.MustCompile(`\b(Flow|Sharkfin|Hive|Combine|Nexus|Scope|Pylon|Adjutant|Anvil|PushRelay|Voidable|Proto)\b|—`)
	resp := SharedCapabilities()
	var texts []string
	for _, c := range resp.GetCapabilities() {
		texts = append(texts, c.GetCategory(), c.GetLabel(), c.GetDescription())
	}
	for _, k := range resp.GetScopeKeys() {
		texts = append(texts, k.GetLabel(), k.GetDescription())
	}
	for _, text := range texts {
		if m := codename.FindString(text); m != "" {
			t.Errorf("%q contains %q", text, m)
		}
	}
}
