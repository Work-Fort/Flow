// SPDX-License-Identifier: Apache-2.0

// Package policy parses, validates, hot-reloads, and evaluates HuJSON
// authorization policy files for Flow.
package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/tailscale/hujson"

	"github.com/Work-Fort/Flow/internal/domain"
)

// KnownCapabilities lists all valid Flow capability strings (excluding "*").
var KnownCapabilities = map[string]struct{}{
	"project:read":      {},
	"project:write":     {},
	CapProjectProvision: {},
	// Setting up, or cleaning up, Flow's part of a project for a person.
	CapProvisioningDelegateCreate:  {},
	CapProvisioningDelegateCleanup: {},
	CapProvisioningDelegate:        {},
	CapCeremonyRequest:             {},
	CapCeremonyLink:                {},
	CapCeremonyRead:                {},
	CapCeremonyDeliver:             {},
	"template:read":                {},
	"template:write":               {},
	CapInstanceRead:                {},
	"instance:write":               {},
	CapWorkItemRead:                {},
	CapWorkItemCreate:              {},
	CapWorkItemWrite:               {},
	// Moving and changing existing work items. See Rule.gives: work_item:write
	// includes it, except in a rule for some instances.
	CapWorkItemTransition: {},
	"bot:manage":          {},
	"agent:read":          {},
	"agent:schedule":      {},
	// Schedules and agent wakes of other agents. Callers manage their own
	// schedules and wakes without them.
	CapScheduleRead:  {},
	CapScheduleWrite: {},
	CapAgentWake:     {},
	// Telling agents that a resource was shared with them (global).
	CapWakeResourceShare: {},
	"vocabulary:read":    {},
	// CapVocabularyWrite allows creating, changing and deleting vocabularies.
	CapVocabularyWrite: {},
	"audit:read":       {},
	// Webhooks: each source has its own capability, so that one source cannot
	// send events in the name of another.
	CapWebhookReceive:         {},
	CapWebhookReceiveSharkfin: {},
	CapWebhookReceiveCombine:  {},
	// forge:merge gates transitions carrying a merge_pr hook (server-side
	// merge of Flow-opened PRs with Flow's GitHub credentials).
	"forge:merge": {},
	// Reading the sanitized worker traces kept for model research.
	CapWorkerTraceRead: {},
	// Reading how much Flow is used, as ranges (global).
	CapUsageRead: {},
	// Verifying the leases of worker attempts, for Hive (global).
	CapWorkerLeaseRead: {},
	// Handing issues and fix offers to an instance, for other forts.
	CapPeerIntake: {},
	// Agent providers and network settings of local mode (global: they belong
	// to no project).
	CapProviderRead:   {},
	CapProviderManage: {},
	// Starting and stopping persistent agent containers in local mode, for
	// Hive's wake (global).
	CapRuntimeAgentsWrite: {},
	// Holds of workers and persistent agents. Hold and release are for
	// people only; the delegate ones let a service act for a person.
	CapAgentControlHold:            {},
	CapAgentControlRelease:         {},
	CapAgentControlDelegateHold:    {},
	CapAgentControlDelegateRelease: {},
	CapAgentControlDelegate:        {},
	CapAgentControlRead:            {},
	// Reading and changing the runtime settings (global: see globalOnly).
	CapSettingsRead:  {},
	CapSettingsWrite: {},
	// Runtime policy administration (global: only project "*" rules grant
	// these). super_admin implies operate, and operate implies read.
	CapPolicyRead:       {},
	CapPolicyOperate:    {},
	CapPolicySuperAdmin: {},
}

// Capabilities for work items.
const (
	CapInstanceRead = "instance:read"
	CapWorkItemRead = "work_item:read"
	// CapWorkItemCreate allows creating work items in the first step and
	// commenting on work items, with attachments, and nothing else, in any rule.
	CapWorkItemCreate = "work_item:create"
	// CapWorkItemWrite includes CapWorkItemCreate and, except in a rule for some
	// instances, CapWorkItemTransition.
	CapWorkItemWrite = "work_item:write"
	// CapWorkItemTransition allows moving, approving, rejecting, assigning and
	// editing work items.
	CapWorkItemTransition = "work_item:transition"
)

// CapVocabularyWrite allows creating, changing and deleting vocabularies.
const CapVocabularyWrite = "vocabulary:write"

// Capabilities for setting up projects across the services.
const (
	// CapProjectProvision allows a person to plan and run the setup of a project.
	CapProjectProvision = "project:provision"
	// CapProvisioningDelegateCreate and CapProvisioningDelegateCleanup let a
	// service create, or conditionally delete, Flow's part of a project for a
	// person that it names (POST /v1/provisioning/...). Neither includes the
	// other. See delegatesProvisioning for the only rules that give them.
	CapProvisioningDelegateCreate  = "provisioning:delegate_create"
	CapProvisioningDelegateCleanup = "provisioning:delegate_cleanup"
	// CapProvisioningDelegate is deprecated and gives nothing: no route accepts
	// it. It stays known because stored policies that name it must still load.
	CapProvisioningDelegate = "provisioning:delegate"
)

// Capabilities for hardware-key ceremonies (/v1/ceremonies). Without an active
// policy nobody has them, and a bootstrap admin has them only from the policy.
const (
	// CapCeremonyRequest allows asking for a ceremony. Which actions there are, and
	// for whom, is in the ceremony registry.
	CapCeremonyRequest = "ceremony:request"
	// CapCeremonyLink allows linking a ceremony to a gate.
	CapCeremonyLink = "ceremony:link"
	// CapCeremonyRead allows reading every ceremony, not just one's own.
	CapCeremonyRead = "ceremony:read"
	// CapCeremonyDeliver lets a delivery service claim the ceremonies bound to it
	// and report on them. Only a rule that names it gives it: "*" doesn't.
	CapCeremonyDeliver = "ceremony:deliver"
)

// Capabilities for delivering webhooks (POST /v1/webhooks/<source>).
const (
	// CapWebhookReceive is deprecated and gives nothing: no route accepts it. It
	// stays known because stored policies that name it must still load.
	CapWebhookReceive         = "webhook:receive"
	CapWebhookReceiveSharkfin = "webhook:receive:sharkfin"
	CapWebhookReceiveCombine  = "webhook:receive:combine"
)

// Capabilities for schedules and agent wakes.
const (
	CapScheduleRead  = "schedule:read"
	CapScheduleWrite = "schedule:write"
	// CapAgentWake allows waking other agents (POST /v1/wakes), and nothing else:
	// not reading or acknowledging their wakes, nor their schedules. It is
	// privileged because a wake tells an agent in free text what to do.
	CapAgentWake = "agent:wake"
	// CapWakeResourceShare lets the service that owns a resource tell an agent
	// that it was shared with it or taken back (POST /v1/resource-share-events),
	// and nothing else. Flow writes the text, and which services own which kinds
	// of resource doesn't depend on the policy.
	CapWakeResourceShare = "wake:resource_share"
)

// Capabilities for agent providers and network settings.
const (
	CapProviderRead = "provider:read"
	// CapProviderManage allows changing providers, the network settings and their
	// secrets.
	CapProviderManage = "provider:manage"
)

// CapWorkerTraceRead allows reading worker traces (GET /v1/items/{id}/traces).
// Every read is audited. Without an active policy nobody may read them.
const CapWorkerTraceRead = "worker_trace:read"

// CapUsageRead allows reading how much the whole of Flow is used, as ranges (GET
// /v1/usage/activity), and nothing else. Without an active policy nobody may.
const CapUsageRead = "usage:read"

// CapWorkerLeaseRead allows reading the lease of a worker attempt (GET
// /v1/worker-attempts/{attempt_id}/lease), and nothing else. Hive needs it before
// it issues a worker's certificate. Only a rule that names it gives it: "*"
// doesn't.
const CapWorkerLeaseRead = "worker_lease:read"

// CapPeerIntake lets another fort submit intakes to an instance that lists it as a
// peer, and read their receipts (/v1/instances/{id}/peer-intake), and nothing
// else. Only a rule that names it gives it: "*" doesn't.
const CapPeerIntake = "peer:intake"

// CapRuntimeAgentsWrite allows starting and stopping persistent agents' containers
// (POST /v1/runtime/agents/{id}/start and /stop, local mode only).
const CapRuntimeAgentsWrite = "runtime:agents:write"

// Capabilities for holds (POST /v1/holds and friends). Agents and services
// never hold or release, whatever the policy grants them.
const (
	CapAgentControlHold    = "agent_control:hold"
	CapAgentControlRelease = "agent_control:release"
	// CapAgentControlDelegateHold and CapAgentControlDelegateRelease let a
	// service hold, or release, for a person that it names (POST
	// /v1/delegated/holds and friends). Neither includes the other. See
	// delegatesHolds for the only rules that give them.
	CapAgentControlDelegateHold    = "agent_control:delegate_hold"
	CapAgentControlDelegateRelease = "agent_control:delegate_release"
	// CapAgentControlDelegate is deprecated and gives nothing: no route accepts
	// it. It stays known because stored policies that name it must still load.
	CapAgentControlDelegate = "agent_control:delegate"
	CapAgentControlRead     = "agent_control:read"
)

// Capabilities for the runtime settings (/v1/settings/runtime). Neither includes
// the other. Only a rule for all projects gives them: by name, with "*", or by
// making an admin (see Rule.gives). Without an active policy nobody has them, and
// a bootstrap admin has them only from the policy.
const (
	CapSettingsRead = "settings:read"
	// CapSettingsWrite allows changing the settings, together with CapSettingsRead.
	CapSettingsWrite = "settings:write"
)

// globalOnly reports whether only a rule for all projects, without instances,
// gives capability. A rule that names it and is none is refused.
func globalOnly(capability string) bool {
	return capability == CapSettingsRead || capability == CapSettingsWrite
}

// deprecatedCapabilities are known but give nothing.
var deprecatedCapabilities = []string{CapWebhookReceive, CapAgentControlDelegate, CapProvisioningDelegate}

// delegatesHolds reports whether capability lets a service hold or release for
// a person. Only a rule that names the capability, the service by its exact
// subject, and one target by its immutable ID (a project "prj_..." or an agent
// "agent:<id>") gives it: never "*", a group, a team, a prefix, a project name
// or being a bootstrap admin.
func delegatesHolds(capability string) bool {
	return capability == CapAgentControlDelegateHold || capability == CapAgentControlDelegateRelease
}

// delegatesProvisioning reports whether capability lets a service create or
// clean up Flow's part of a project for a person. Only a rule that names the
// capability, the service by its exact subject, and one team by its immutable
// Hive ID ("team:<id>") gives it: never "*", a group, a team of callers, a
// prefix, a project or being a bootstrap admin.
func delegatesProvisioning(capability string) bool {
	return capability == CapProvisioningDelegateCreate || capability == CapProvisioningDelegateCleanup
}

// delegates reports whether capability lets a service act for a person, so that
// only a rule for exact services and one exact target gives it.
func delegates(capability string) bool {
	return delegatesHolds(capability) || delegatesProvisioning(capability)
}

// mustBeNamed reports whether only a rule that names capability gives it:
// neither "*", policy:operate, policy:super_admin nor being a bootstrap admin does.
func mustBeNamed(capability string) bool {
	return capability == CapProvisioningDelegate || capability == CapAgentControlDelegate || capability == CapCeremonyDeliver ||
		capability == CapWorkerLeaseRead || capability == CapPeerIntake || delegates(capability)
}

// AgentTargetPrefix starts the project value of a rule for one persistent
// agent: "agent:<Hive agent ID>", the form that hold targets have.
const AgentTargetPrefix = "agent:"

// targetsAgent returns the agent that a rule's project value names, if any.
func targetsAgent(project string) (id string, ok bool) {
	return strings.CutPrefix(project, AgentTargetPrefix)
}

// TeamTargetPrefix starts the project value of a rule for one team:
// "team:<Hive team ID>". Unlike a principal "team:<slug>" it names the team that
// is acted for, not the callers.
const TeamTargetPrefix = "team:"

// targetsTeam returns the team that a rule's project value names, if any.
func targetsTeam(project string) (id string, ok bool) {
	return strings.CutPrefix(project, TeamTargetPrefix)
}

// TargetRef returns the target that a project value "agent:<id>" or "team:<id>"
// names. ok is false for any other value.
func TargetRef(project string) (ref ProjectRef, ok bool) {
	if id, ok := targetsAgent(project); ok {
		return ProjectRef{Agent: id}, true
	}
	id, ok := targetsTeam(project)
	return ProjectRef{Team: id}, ok
}

// Policy administration capabilities.
const (
	CapPolicyRead = "policy:read"
	// CapPolicyOperate makes an admin: any policy change that
	// ValidateDelegatedChange allows, and, in a rule for all projects, every other
	// capability but CapPolicySuperAdmin and those that must be named.
	CapPolicyOperate = "policy:operate"
	// CapPolicySuperAdmin includes CapPolicyOperate. All that it adds is changing
	// who is a super admin.
	CapPolicySuperAdmin = "policy:super_admin"
)

// Policy defines coarse group memberships and Flow capability rules loaded from HuJSON.
// Top-level keys owned by other services (such as "channels", "hive", or "nexus")
// are ignored.
type Policy struct {
	Groups map[string][]string `json:"groups"`
	Flow   []Rule              `json:"flow"`

	// source is the document that the policy was read from, if there is one,
	// and tests are the ones in it.
	source     []byte
	tests      []AssertionTest
	testIssues issueList

	// teams are the members of Hive's teams, by slug, or nil if they are not
	// known. They are never part of the document.
	teams map[string][]TeamMember
	// callerKind is set by ForKind.
	callerKind string
}

// setSource makes source, a document that Parse accepts, the one of p.
func (p *Policy) setSource(source []byte) {
	p.source = bytes.Clone(source)
	p.tests, p.testIssues = readTests(source)
}

// ProjectRef is a project as policy rules see it: rules may name it by ID or by
// name, so both always travel together. The zero value stands for a global
// operation or a project that could not be loaded; only "*" rules match it. A
// ref with only a Name is a name that no project has (any more).
type ProjectRef struct {
	ID   string
	Name string
	// Instance is the instance of the project that is acted on, or the zero
	// value for the project as a whole, which rules for some instances never
	// match.
	Instance InstanceRef
	// Agent is the exact Hive ID of the persistent agent that is acted on. An
	// agent belongs to no project, so ID and Name are then empty, and only rules
	// for "*" and for "agent:<this ID>" match.
	Agent string
	// Team is the exact Hive ID of the team that a service sets up a project
	// for. ID and Name are then empty, and only rules for "*" and for
	// "team:<this ID>" match.
	Team string
}

// InstanceRef is a workflow instance as policy rules see it: they may name it
// by ID or by key.
type InstanceRef struct {
	ID  string
	Key string
}

// In returns r with inst as the instance that is acted on.
func (r ProjectRef) In(inst *domain.WorkflowInstance) ProjectRef {
	r.Instance = InstanceRef{}
	if inst != nil {
		r.Instance = InstanceRef{ID: inst.ID, Key: inst.Key}
	}
	return r
}

// RefOf returns the reference to p (the zero value for nil).
func RefOf(p *domain.Project) ProjectRef {
	if p == nil {
		return ProjectRef{}
	}
	return ProjectRef{ID: p.ID, Name: p.Name}
}

// Same reports whether both refer to one project: by ID when both have one,
// otherwise by name.
func (r ProjectRef) Same(other ProjectRef) bool {
	if r.ID != "" && other.ID != "" {
		return r.ID == other.ID
	}
	return r.Name != "" && r.Name == other.Name
}

// Rule grants capabilities on matching projects to matching principals. Project
// is "*", "self", a project ID (prj_..., exact only), a persistent agent
// ("agent:<Hive agent ID>", exact only), a team ("team:<Hive team ID>", exact
// only) or a project name, which may be a path.Match pattern. The capability "*" stands for all of them, but
// for privileged ones only if Project is "*". A
// principal is a subject or username, "group:<name>", "*" for every caller, or
// "<prefix>*" for every subject (never username) starting with prefix.
//
// Instances limits the rule to these workflow instances of its projects, each
// an ID (ins_...) or a key, both exact. Only capabilities on one instance can be
// limited like this: "*" is refused, and work_item:write does not include
// work_item:transition.
type Rule struct {
	ID           string   `json:"id,omitempty"`
	Description  string   `json:"description,omitempty"`
	Project      string   `json:"project"`
	Instances    []string `json:"instances,omitempty"`
	Principals   []string `json:"principals"`
	Capabilities []string `json:"capabilities"`
}

// Parse parses and validates a HuJSON or JSON policy document.
// Unknown top-level keys are ignored so a single shared permissions.hujson
// can hold sections for multiple WorkFort services. Fields inside "groups"
// and "flow" rules are strictly validated.
func Parse(data []byte) (*Policy, error) {
	std, err := hujson.Standardize(bytes.Clone(data))
	if err != nil {
		return nil, fmt.Errorf("standardize hujson: %w", err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(std, &top); err != nil {
		return nil, fmt.Errorf("decode policy object: %w", err)
	}

	p := &Policy{
		Groups: make(map[string][]string),
	}

	if rawGroups, ok := top["groups"]; ok && !isNullJSON(rawGroups) {
		if err := decodeStrict(rawGroups, &p.Groups); err != nil {
			return nil, fmt.Errorf("decode groups: %w", err)
		}
	}

	if rawFlow, ok := top["flow"]; ok && !isNullJSON(rawFlow) {
		if err := decodeStrict(rawFlow, &p.Flow); err != nil {
			return nil, fmt.Errorf("decode flow rules: %w", err)
		}
	}

	if err := p.Validate(); err != nil {
		return nil, err
	}
	p.setSource(data)
	return p, nil
}

// Validate checks group names, members, and rules.
func (p *Policy) Validate() error {
	for gName, members := range p.Groups {
		if strings.TrimSpace(gName) == "" {
			return problemf("invalid_group", "groups", "groups: empty group name")
		}
		for i, m := range members {
			if strings.TrimSpace(m) == "" {
				return problemf(codeEmptyPrincipals, "groups", "groups[%q][%d]: empty member", gName, i)
			}
		}
	}

	ids := make(map[string]struct{}, len(p.Flow))
	for i, rule := range p.Flow {
		if rule.ID != "" {
			if _, dup := ids[rule.ID]; dup {
				return problemf("duplicate_rule_id", fmt.Sprintf("rules[%d]", i), "flow[%d]: duplicate rule id %q", i, rule.ID)
			}
			ids[rule.ID] = struct{}{}
		}
		if strings.TrimSpace(rule.Project) == "" {
			return problemf(codeInvalidPattern, fmt.Sprintf("rules[%d]", i), "flow[%d]: project pattern is required", i)
		}
		if rule.Project != "*" && rule.Project != "self" {
			if _, err := path.Match(rule.Project, "probe"); err != nil {
				return problemf(codeInvalidPattern, fmt.Sprintf("rules[%d]", i), "flow[%d]: invalid project glob %q: %w", i, rule.Project, err)
			}
		}
		if len(rule.Principals) == 0 {
			return problemf(codeEmptyPrincipals, fmt.Sprintf("rules[%d]", i), "flow[%d]: principals must not be empty", i)
		}
		for j, pr := range rule.Principals {
			pr = strings.TrimSpace(pr)
			if pr == "" {
				return problemf(codeEmptyPrincipals, fmt.Sprintf("rules[%d]", i), "flow[%d].principals[%d]: principal must not be empty", i, j)
			}
			if strings.HasPrefix(pr, "group:") && strings.TrimSpace(strings.TrimPrefix(pr, "group:")) == "" {
				return problemf(codeEmptyPrincipals, fmt.Sprintf("rules[%d]", i), "flow[%d].principals[%d]: group name must not be empty", i, j)
			}
		}
		if len(rule.Capabilities) == 0 {
			return problemf("empty_grants", fmt.Sprintf("rules[%d]", i), "flow[%d]: capabilities must not be empty", i)
		}
		for j, inst := range rule.Instances {
			if domain.LooksLikeInstanceID(inst) && inst == strings.TrimSpace(inst) {
				continue
			}
			if err := domain.ValidateKey(inst); err != nil {
				return problemf(codeInvalidPattern, fmt.Sprintf("rules[%d]", i), "flow[%d].instances[%d]: %q is neither an instance ID (%s...) nor an instance key", i, j, inst, domain.InstanceIDPrefix)
			}
		}
		for j, capName := range rule.Capabilities {
			if globalOnly(capName) && !rule.everyProject() {
				return problemf(codeGlobalOnly, fmt.Sprintf("rules[%d]", i), "flow[%d].capabilities[%d]: only a rule for all projects (\"*\"), without instances, can grant %q", i, j, capName)
			}
			if rule.limited() && !sharedByCapability[capName].byInstance {
				return problemf(codeUnknownScopeKey, fmt.Sprintf("rules[%d]", i), "flow[%d].capabilities[%d]: a rule with instances cannot grant %q, only %s", i, j, capName, strings.Join(instanceCapabilities(), ", "))
			}
			if capName == "*" {
				continue
			}
			if _, ok := KnownCapabilities[capName]; !ok {
				return problemf(codeUnknownPermission, fmt.Sprintf("rules[%d]", i), "flow[%d].capabilities[%d]: unknown capability %q", i, j, capName)
			}
		}
	}

	return nil
}

func isNullJSON(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeStrict(raw json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("unexpected trailing data")
	}
	return nil
}

// LoadFile reads, parses, and validates a policy file from disk.
func LoadFile(filePath string) (*Policy, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read policy file %s: %w", filePath, err)
	}
	return Parse(data)
}

// EffectiveGroups returns the deduplicated, sorted union of tokenGroups and any
// policy groups that list subject or username as a member.
func (p *Policy) EffectiveGroups(subject, username string, tokenGroups []string) []string {
	set := make(map[string]struct{}, len(tokenGroups))
	for _, g := range tokenGroups {
		if g = strings.TrimSpace(g); g != "" {
			set[g] = struct{}{}
		}
	}
	if p != nil {
		for groupName, members := range p.Groups {
			for _, m := range members {
				if (subject != "" && m == subject) || (username != "" && m == username) {
					set[groupName] = struct{}{}
					break
				}
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// Can reports whether the caller (identified by subject, username, tokenGroups,
// and optional caller project) is allowed to exercise capability on target.
// Default is deny if policy is nil or no rule matches.
//
// Project matching semantics:
//   - "*" matches any target (including the zero value for global operations).
//   - "self" matches only when caller and target are the same project (see
//     ProjectRef.Same). Callers with no project receive no rights from "self" rules.
//   - Anything starting with "prj_" matches the target's ID exactly, and never a
//     name: a project named like another project's ID gains nothing from it.
//   - "agent:<id>" matches only that persistent agent, by its exact ID.
//   - "team:<id>" matches only that Hive team, by its exact ID.
//   - Any other pattern matches the target's name via path.Match, never its ID.
//
// A rule with instances also needs target.Instance to be one of them.
func (p *Policy) Can(subject, username string, tokenGroups []string, capability string, target, caller ProjectRef) bool {
	if p == nil {
		return false
	}
	if _, valid := KnownCapabilities[capability]; !valid {
		return false
	}

	groups := p.EffectiveGroups(subject, username, tokenGroups)
	groupSet := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		groupSet[g] = struct{}{}
	}

	for _, rule := range p.Flow {
		if rule.covers(capability, target, caller) && p.matchesPrincipal(rule.grantees(capability), subject, username, groupSet) {
			return true
		}
	}
	return false
}

// covers reports whether r gives capability on target to its principals.
func (r Rule) covers(capability string, target, caller ProjectRef) bool {
	return matchProject(r.Project, target, caller) && r.matchInstance(target.Instance) && r.gives(capability)
}

// grantees returns the principals of r that it can give capability to.
func (r Rule) grantees(capability string) []string {
	if !delegates(capability) {
		return r.Principals
	}
	return slices.DeleteFunc(slices.Clone(r.Principals), func(entry string) bool { return !exactName(entry) })
}

// exactName reports whether a principal entry is the name of one caller.
func exactName(entry string) bool {
	kind, _ := classify(entry)
	return kind == entryExact && !isTeam(entry)
}

// exactTarget reports whether r is for one target that delegated capability can
// be given on, by immutable ID: a team for provisioning, else a project or agent.
func (r Rule) exactTarget(capability string) bool {
	if delegatesProvisioning(capability) {
		id, ok := targetsTeam(r.Project)
		return ok && validTargetID(id)
	}
	if id, ok := targetsAgent(r.Project); ok {
		return validTargetID(id)
	}
	return domain.LooksLikeProjectID(r.Project)
}

// IsTeamID reports whether id can be a literal Hive team ID, not a pattern.
func IsTeamID(id string) bool { return validTargetID(id) }

// ProvisioningOperations returns the operations of Flow that a service can do for a
// person. None includes another.
func ProvisioningOperations() []string {
	return []string{CapProvisioningDelegateCreate, CapProvisioningDelegateCleanup}
}

func validTargetID(id string) bool {
	return id != "" && !strings.ContainsAny(id, "*?[]\\: \t\r\n")
}

// NamesExactly reports whether a rule or group of p lists name itself, not
// just a prefix of it or everyone.
func (p *Policy) NamesExactly(name string) bool {
	if p == nil || name == "" {
		return false
	}
	for _, members := range p.Groups {
		if slices.Contains(members, name) {
			return true
		}
	}
	return slices.ContainsFunc(p.Flow, func(r Rule) bool {
		return slices.ContainsFunc(r.Principals, func(entry string) bool { return exactName(entry) && entry == name })
	})
}

// CallerSet describes a set of possible callers by their names and groups.
type CallerSet interface {
	OwnsName(name string) bool
	// MayOwnPrefix reports whether a name of the set can start with prefix.
	MayOwnPrefix(prefix string) bool
	OwnsGroup(group string) bool
}

// MayGrant reports whether a rule can grant capability on target to a caller of
// set. "self" rules count for every target, since a caller's project is not
// known here.
func (p *Policy) MayGrant(set CallerSet, capability string, target ProjectRef) bool {
	if p == nil {
		return false
	}
	for _, rule := range p.Flow {
		if rule.Project != "self" && !matchProject(rule.Project, target, ProjectRef{}) || !rule.matchInstance(target.Instance) || !rule.gives(capability) {
			continue
		}
		for _, entry := range rule.grantees(capability) {
			switch kind, name := classify(entry); {
			case kind == entryAny,
				kind == entryExact && set.OwnsName(name),
				kind == entryPrefix && set.MayOwnPrefix(name),
				kind == entryGroup && (set.OwnsGroup(name) || slices.ContainsFunc(p.Groups[name], set.OwnsName)):
				return true
			}
		}
	}
	return false
}

// CanAnywhere is Can for data that belongs to no project but should be seen
// only by people who work in one: it reports whether a rule grants capability
// on any project. "self" rules count for callers that have a project.
func (p *Policy) CanAnywhere(subject, username string, tokenGroups []string, capability string, caller ProjectRef) bool {
	if p == nil {
		return false
	}
	if _, valid := KnownCapabilities[capability]; !valid {
		return false
	}
	groupSet := map[string]struct{}{}
	for _, g := range p.EffectiveGroups(subject, username, tokenGroups) {
		groupSet[g] = struct{}{}
	}
	for _, r := range p.Flow {
		if !r.gives(capability) || r.Project == "self" && !caller.Same(caller) {
			continue
		}
		if p.matchesPrincipal(r.grantees(capability), subject, username, groupSet) {
			return true
		}
	}
	return false
}

func matchProject(pattern string, target, caller ProjectRef) bool {
	if id, ok := targetsAgent(pattern); ok {
		return id != "" && id == target.Agent
	}
	if id, ok := targetsTeam(pattern); ok {
		return id != "" && id == target.Team
	}
	switch {
	case pattern == "*":
		return true
	case pattern == "self":
		return target.Same(caller)
	case domain.LooksLikeProjectID(pattern):
		return pattern == target.ID
	case target.Name == "":
		return false
	default:
		matched, err := path.Match(pattern, target.Name)
		return err == nil && matched
	}
}

// InstanceRules returns p with only its rules for some instances.
func (p *Policy) InstanceRules() *Policy {
	if p == nil {
		return nil
	}
	out := &Policy{Groups: p.Groups, teams: p.teams}
	for _, r := range p.Flow {
		if r.limited() {
			out.Flow = append(out.Flow, r)
		}
	}
	return out
}

// WithoutInstanceRules returns p without its rules for some instances.
func (p *Policy) WithoutInstanceRules() *Policy {
	if p == nil {
		return nil
	}
	return &Policy{Groups: p.Groups, Flow: slices.DeleteFunc(slices.Clone(p.Flow), Rule.limited), teams: p.teams}
}

// everyProject reports whether r is for all projects, and for operations that
// belong to none.
func (r Rule) everyProject() bool { return r.Project == "*" && !r.limited() }

// limited reports whether r is only for some instances of its projects.
func (r Rule) limited() bool { return len(r.Instances) > 0 }

// matchInstance reports whether r covers target. An entry is an ID or a key,
// never both: no key may look like an ID.
func (r Rule) matchInstance(target InstanceRef) bool {
	if !r.limited() {
		return true
	}
	return slices.ContainsFunc(r.Instances, func(entry string) bool {
		if domain.LooksLikeInstanceID(entry) {
			return entry == target.ID
		}
		return entry != "" && entry == target.Key
	})
}

// gives reports whether r lists want, or a capability that includes it. "*"
// includes every capability in a rule for all projects. In any other rule
// ("self" too) it never includes a privileged one: that has to be named.
// work_item:write always includes work_item:create, but work_item:transition
// only in a rule without instances.
//
// In a rule for all projects, policy:super_admin includes the same as "*", and
// policy:operate all of that but policy:super_admin. Both do so for capabilities
// that are added later, too. See mustBeNamed and delegates for what none of them
// ever gives.
func (r Rule) gives(want string) bool {
	if delegates(want) && !r.exactTarget(want) {
		return false
	}
	if globalOnly(want) && !r.everyProject() {
		return false
	}
	if r.limited() {
		return sharedByCapability[want].byInstance && (slices.Contains(r.Capabilities, want) ||
			want == CapWorkItemCreate && slices.Contains(r.Capabilities, CapWorkItemWrite))
	}
	for _, c := range r.Capabilities {
		if c == want || c == "*" && !mustBeNamed(want) && (r.everyProject() || !sharedByCapability[want].privileged) {
			return true
		}
		if r.everyProject() && !mustBeNamed(want) && (c == CapPolicySuperAdmin || c == CapPolicyOperate && want != CapPolicySuperAdmin) {
			return true
		}
		switch want {
		case CapWorkItemCreate, CapWorkItemTransition:
			if c == CapWorkItemWrite {
				return true
			}
		case CapPolicyRead:
			if c == CapPolicyOperate || c == CapPolicySuperAdmin {
				return true
			}
		case CapPolicyOperate:
			if c == CapPolicySuperAdmin {
				return true
			}
		}
	}
	return false
}

func (p *Policy) matchesPrincipal(principals []string, subject, username string, groupSet map[string]struct{}) bool {
	return slices.ContainsFunc(principals, func(entry string) bool { return p.matchesEntry(entry, subject, username, groupSet) })
}

// matchesEntry is matchesPrincipal for one entry.
func (p *Policy) matchesEntry(entry, subject, username string, groupSet map[string]struct{}) bool {
	if isTeam(entry) { // before the names: nobody can be called like a team
		return p.inTeam(entry, subject, username)
	}
	switch kind, name := classify(entry); kind {
	case entryAny:
		return true
	case entryGroup:
		_, ok := groupSet[name]
		return ok
	case entryPrefix:
		// Subject only: people may choose their own username.
		return strings.HasPrefix(subject, name)
	case entryExact:
		return (subject != "" && name == subject) || (username != "" && name == username)
	}
	return false
}
