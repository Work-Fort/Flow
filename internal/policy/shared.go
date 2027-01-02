// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"google.golang.org/protobuf/proto"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// This file maps the policy to workfort.policy.v1, the model that every
// WorkFort service shares (docs/policy-v1.md in Proto).

const (
	sharedService = "flow"
	scopeProject  = "project"
	scopeInstance = "instance"
)

// sharedCapability describes one of KnownCapabilities for people.
type sharedCapability struct {
	capability  string
	category    string
	label       string
	description string
	// privileged capabilities are never given by "*" in a rule for some projects,
	// and a grant to a team is worth a warning. It does not say who may change who
	// holds them (see ValidateDelegatedChange).
	privileged bool
	// byProject is set if a rule for some projects can give the capability. The
	// checks of the others name no project, so only a rule for "*" gives them.
	byProject bool
	// byInstance is set if a rule for some instances can give the capability.
	byInstance bool
}

// sharedCapabilities describes every one of KnownCapabilities, in the order that
// the editor shows them.
var sharedCapabilities = []sharedCapability{
	{"project:read", "Projects", "Read projects", "See projects and their settings.", false, true, false},
	{"project:write", "Projects", "Change projects", "Create, change and delete projects. Creating one needs this for all projects.", false, true, false},
	{CapProjectProvision, "Projects", "Set up projects", "Set up a new or imported project with its repository, channel, board and agents.", false, false, false},
	{CapProvisioningDelegateCreate, "Projects", "Set up projects for a person", "Lets a service create the Workflows part of a project for a person that it names, who must be allowed to do it. Only for a service by its exact name, and for one team ID.", true, true, false},
	{CapProvisioningDelegateCleanup, "Projects", "Clean up projects for a person", "Lets a service remove the unused parts of a project setup for a person that it names, who must be allowed to do it. Only for a service by its exact name, and for one team ID.", true, true, false},
	{CapProvisioningDelegate, "Projects", "Set up projects for a person (deprecated)", "Gives nothing any more. Give the permission to set up projects for a person, to clean them up for a person, or both instead.", true, false, false},

	{"template:read", "Workflows", "Read workflow templates", "See the templates that workflows are made from.", false, false, false},
	{"template:write", "Workflows", "Change workflow templates", "Create, change and delete workflow templates.", false, false, false},
	{CapInstanceRead, "Workflows", "Read workflows", "See the running workflows of a project and their settings.", false, true, true},
	{"instance:write", "Workflows", "Change workflows", "Create and change the workflows of a project, and manage the workers of its work items.", false, true, false},
	{"vocabulary:read", "Workflows", "Read vocabularies", "See the vocabularies that bots use for their messages.", false, false, false},
	{CapVocabularyWrite, "Workflows", "Change vocabularies", "Create, change and delete vocabularies.", false, false, false},

	{CapWorkItemRead, "Work items", "Read work items", "See work items with their comments, history and milestones.", false, true, true},
	{CapWorkItemCreate, "Work items", "Only create and comment on work items", "Create work items in the first step and comment on work items, with attachments. Never gives \"Move and change work items\".", false, true, true},
	{CapWorkItemWrite, "Work items", "Create and comment on work items", "Create work items and comment on them, with attachments. Also gives \"Move and change work items\", except in a rule for some workflows.", false, true, true},
	{CapWorkItemTransition, "Work items", "Move and change work items", "Move, approve, reject, assign and edit existing work items.", false, true, true},
	{"forge:merge", "Work items", "Merge pull requests", "Move a work item through a step that merges its pull request. Needs the permission to change work items too.", true, true, false},

	{CapCeremonyRequest, "Ceremonies", "Ask for hardware-key ceremonies", "Ask a person to confirm an action with their hardware key. Only actions that are registered can be asked for.", true, false, false},
	{CapCeremonyLink, "Ceremonies", "Link ceremonies to gates", "Let a hardware-key ceremony open the gate of a work item that waits for it.", true, true, true},
	{CapCeremonyRead, "Ceremonies", "Read all ceremonies", "See every hardware-key ceremony. Everyone sees the ones they take part in without it.", true, false, false},
	{CapCeremonyDeliver, "Ceremonies", "Deliver ceremonies", "Lets a delivery service carry out the ceremonies that are bound to it, and report on them. Never given by a rule for everything.", true, false, false},

	{"agent:read", "Agents", "Read agents", "See agents and what they work on. With this on any project, also see the list of people and agents.", false, true, false},
	{"agent:schedule", "Agents", "Schedule agents", "Claim and release agents, and act on their schedules and wakes.", true, true, false},
	{CapAgentWake, "Agents", "Wake other agents", "Wake any agent and tell it what to do. Gives no access to schedules.", true, false, false},
	{CapWakeResourceShare, "Agents", "Tell agents about shared resources", "Lets a service tell an agent that a resource was shared with it or taken back. Only for the service that owns the resource.", true, false, false},
	{"bot:manage", "Agents", "Manage bots and API keys", "Set up the bot of a project, and create API keys. Listing and revoking API keys needs this for all projects.", true, true, false},
	{CapScheduleRead, "Agents", "Read other agents' schedules", "See the schedules and wakes of other agents. Everyone sees their own without it.", false, true, false},
	{CapScheduleWrite, "Agents", "Change other agents' schedules", "Create, change and delete schedules and wakes of other agents.", true, true, false},
	{CapRuntimeAgentsWrite, "Agents", "Start and stop agents", "Start and stop the containers of persistent agents on a local install.", true, false, false},
	{CapWorkerLeaseRead, "Agents", "Verify worker leases", "Lets Teams check that a worker still runs before it issues a certificate for it. Gives no access to work items. Never given by a rule for everything.", true, false, false},

	{CapAgentControlRead, "Holds", "Read holds", "See which workers and agents are on hold, and why.", false, true, false},
	{CapAgentControlHold, "Holds", "Put on hold", "Put workers and agents on hold. Only people can use it.", false, true, false},
	{CapAgentControlRelease, "Holds", "Release holds", "Let held workers and agents go on. Only people can use it.", false, true, false},
	{CapAgentControlDelegateHold, "Holds", "Put on hold for a person", "Lets a service put workers and agents on hold for a person that it names, who must be allowed to do it. Only for a service by its exact name, and for one project ID or one agent.", true, true, false},
	{CapAgentControlDelegateRelease, "Holds", "Release holds for a person", "Lets a service release holds for a person that it names, who must be allowed to do it. Only for a service by its exact name, and for one project ID or one agent.", true, true, false},
	{CapAgentControlDelegate, "Holds", "Hold and release for a person (deprecated)", "Gives nothing any more. Give the permission to put on hold for a person, to release for a person, or both instead.", true, true, false},

	{CapWebhookReceiveSharkfin, "Integrations", "Send Chat events", "Deliver Chat webhooks to Workflows, including people's answers to gate cards. Only for Chat.", true, false, false},
	{CapWebhookReceiveCombine, "Integrations", "Send Assets events", "Deliver Assets webhooks to Workflows. Only for Assets.", true, false, false},
	{CapWebhookReceive, "Integrations", "Send webhooks (deprecated)", "Gives nothing any more. Give the permission for Chat events or for Assets events instead.", false, false, false},
	{CapPeerIntake, "Integrations", "Hand over issues and fixes from another fort", "Lets another fort submit issues and fix offers to a workflow that lists it as a peer, and see what became of them. Gives no access to work items. Never given by a rule for everything.", true, true, true},
	{CapProviderRead, "Integrations", "Read agent providers", "See the agent providers and network settings of a local install, without their secrets.", false, false, false},
	{CapProviderManage, "Integrations", "Manage agent providers", "Change the agent providers and network settings of a local install, and their secrets.", true, false, false},

	{"audit:read", "Audit", "Read the audit trail", "See who did what and when.", true, true, false},
	{CapWorkerTraceRead, "Audit", "Read worker traces", "Read the recorded sessions of workers, with secrets removed. Every read is recorded.", true, true, false},
	{CapUsageRead, "Audit", "Read usage ranges", "See roughly how many work items were created and worked on in all of Workflows, and how many step changes there were, as ranges. Shows no work items, people or exact counts.", true, false, false},

	{CapSettingsRead, "Settings", "Read runtime settings", "See the settings of Workflows that can be changed while it runs, and whether they are in effect.", true, false, false},
	{CapSettingsWrite, "Settings", "Change runtime settings", "Change the settings of Workflows while it runs, such as whether it starts sleeping agents. Needs the permission to read them too.", true, false, false},

	{CapPolicyRead, "Permissions", "Read permissions", "See the permission policy and its earlier revisions, and test what it allows.", true, false, false},
	{CapPolicyOperate, "Permissions", "Onboard people and agents", "Make any change to the permission policy, except to grant or revoke super admin rights. For all projects, it also gives every other permission, except those that are never given by a rule for everything.", true, false, false},
	{CapPolicySuperAdmin, "Permissions", "Administer permissions", "Grant or revoke super admin rights. Also gives everything that an admin can do.", true, false, false},
}

// sharedNames are the canonical shared names that are not just the capability
// with the service in front.
var sharedNames = map[string]string{
	// Shared names have exactly three parts.
	CapRuntimeAgentsWrite:     "flow:runtime_agents:write",
	CapWebhookReceiveSharkfin: "flow:webhook_receive:sharkfin",
	CapWebhookReceiveCombine:  "flow:webhook_receive:combine",
}

var sharedByCapability = func() map[string]sharedCapability {
	m := make(map[string]sharedCapability, len(sharedCapabilities))
	for _, c := range sharedCapabilities {
		m[c.capability] = c
	}
	return m
}()

// instanceCapabilities lists what a rule for some instances can give.
func instanceCapabilities() []string {
	var out []string
	for _, c := range sharedCapabilities {
		if c.byInstance {
			out = append(out, c.capability)
		}
	}
	return out
}

func sharedName(capability string) string {
	if name, ok := sharedNames[capability]; ok {
		return name
	}
	return sharedService + ":" + capability
}

// SharedCapabilities describes every known capability and scope key.
func SharedCapabilities() *policyv1.ListCapabilitiesResponse {
	resp := &policyv1.ListCapabilitiesResponse{
		Service: sharedService,
		ScopeKeys: []*policyv1.ScopeKey{{
			Key: scopeProject, Label: "Project", ValueSyntax: "project",
			Description: "A project name or a pattern for names (\"app-*\"), an exact project ID (\"prj_...\"), \"self\" for the caller's own project, or \"*\" for all projects. For holds also one persistent agent (\"agent:<Teams agent ID>\"). For setting up projects for a person only one team (\"team:<Teams team ID>\"). " +
				"The permission \"*\" includes privileged permissions only for all projects. For any other project value it gives only the ordinary permissions.",
			Examples: []string{"flow", "app-*", "self", "*"},
		}, {
			Key: scopeInstance, Label: "Workflow", ValueSyntax: "instance",
			Description: "One workflow of the project: its exact ID (\"ins_...\") or its key, without patterns. Without it, a grant covers every workflow of the project. " +
				"With it, creating and commenting on work items does not include moving and changing them.",
			Examples: []string{"ins_d9bc4ccc", "feedback"},
		}},
		// Flow refuses bundle_assignments and does not read Hive's central ones.
		BundlesSupported: proto.Bool(false),
	}
	for _, c := range sharedCapabilities {
		out := &policyv1.Capability{
			Name: sharedName(c.capability), Label: c.label, Description: c.description,
			Aliases: []string{c.capability}, Privileged: c.privileged, Category: c.category,
		}
		if c.byProject {
			out.ScopeKeys = []string{scopeProject}
		}
		if c.byInstance {
			out.ScopeKeys = append(out.ScopeKeys, scopeInstance)
		}
		resp.Capabilities = append(resp.Capabilities, out)
	}
	return resp
}

// Shared returns p in the shared model: one rule per rule, in order, the groups
// by name, and the tests.
func (p *Policy) Shared() *policyv1.Policy {
	out := &policyv1.Policy{}
	if p == nil {
		return out
	}
	for _, name := range sortedKeys(p.Groups) {
		out.Groups = append(out.Groups, &policyv1.Group{Name: name, Members: p.Groups[name]})
	}
	for _, r := range p.Flow {
		out.Rules = append(out.Rules, &policyv1.Rule{
			Id: r.ID, Description: r.Description, Principals: r.Principals, Grants: r.sharedGrants(),
		})
	}
	for _, t := range p.tests {
		out.Tests = append(out.Tests, &policyv1.AssertionTest{
			Name: t.Name, Principal: t.Principal, Resource: t.Resource, Allow: t.Allow, Deny: t.Deny,
		})
	}
	return out
}

// sharedGrants lists what r gives. In a rule for some projects, "*" becomes the
// ordinary capabilities that such a rule can give (see gives).
func (r Rule) sharedGrants() []*policyv1.Grant {
	if r.limited() {
		// One grant for each instance: a scope value names only one.
		var grants []*policyv1.Grant
		for _, inst := range r.Instances {
			for _, c := range r.Capabilities {
				grants = append(grants, &policyv1.Grant{
					Permission: sharedName(c), Scope: map[string]string{scopeProject: r.Project, scopeInstance: inst},
				})
			}
		}
		return grants
	}
	if r.everyProject() {
		var grants []*policyv1.Grant
		for _, c := range r.Capabilities {
			name := c
			if c != "*" {
				name = sharedName(c)
			}
			grants = append(grants, &policyv1.Grant{Permission: name})
		}
		return grants
	}

	var caps []string
	add := func(c string) {
		if !slices.Contains(caps, c) {
			caps = append(caps, c)
		}
	}
	for _, name := range r.Capabilities {
		if name != "*" {
			add(name)
			continue
		}
		for _, c := range sharedCapabilities {
			if !c.privileged && c.byProject {
				add(c.capability)
			}
		}
	}
	grants := make([]*policyv1.Grant, len(caps))
	for i, c := range caps {
		grants[i] = &policyv1.Grant{Permission: sharedName(c), Scope: map[string]string{scopeProject: r.Project}}
	}
	return grants
}

// Source returns p as a policy document that Parse and an import accept: the
// one it was read from, or else a new one.
func (p *Policy) Source() (string, error) {
	if p != nil && len(p.source) > 0 {
		return string(p.source), nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(p.Clone()); err != nil {
		return "", fmt.Errorf("encode policy: %w", err)
	}
	return buf.String(), nil
}
