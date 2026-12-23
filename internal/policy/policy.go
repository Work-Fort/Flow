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
	"project:read":    {},
	"project:write":   {},
	"template:read":   {},
	"template:write":  {},
	"instance:read":   {},
	"instance:write":  {},
	"work_item:read":  {},
	"work_item:write": {},
	"bot:manage":      {},
	"agent:read":      {},
	"agent:schedule":  {},
	// Schedules and agent wakes of other agents. Callers manage their own
	// schedules and wakes without them.
	CapScheduleRead:   {},
	CapScheduleWrite:  {},
	"vocabulary:read": {},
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
	// Agent providers and network settings of local mode (global: they belong
	// to no project).
	CapProviderRead:   {},
	CapProviderManage: {},
	// Starting and stopping persistent agent containers in local mode, for
	// Hive's wake (global).
	CapRuntimeAgentsWrite: {},
	// Holds of workers and persistent agents. Hold and release are for
	// people only; delegate lets a service act for a person.
	CapAgentControlHold:     {},
	CapAgentControlRelease:  {},
	CapAgentControlDelegate: {},
	CapAgentControlRead:     {},
	// Runtime policy administration (global: only project "*" rules grant
	// these). super_admin implies operate, and operate implies read.
	CapPolicyRead:       {},
	CapPolicyOperate:    {},
	CapPolicySuperAdmin: {},
}

// CapVocabularyWrite allows creating, changing and deleting vocabularies.
const CapVocabularyWrite = "vocabulary:write"

// Capabilities for delivering webhooks (POST /v1/webhooks/<source>).
const (
	// CapWebhookReceive is deprecated: only the Sharkfin route still accepts it,
	// in place of CapWebhookReceiveSharkfin.
	CapWebhookReceive         = "webhook:receive"
	CapWebhookReceiveSharkfin = "webhook:receive:sharkfin"
	CapWebhookReceiveCombine  = "webhook:receive:combine"
)

// Capabilities for schedules and agent wakes.
const (
	CapScheduleRead  = "schedule:read"
	CapScheduleWrite = "schedule:write"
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

// CapRuntimeAgentsWrite allows starting and stopping persistent agents' containers
// (POST /v1/runtime/agents/{id}/start and /stop, local mode only).
const CapRuntimeAgentsWrite = "runtime:agents:write"

// Capabilities for holds (POST /v1/holds and friends). Agents and services
// never hold or release, whatever the policy grants them.
const (
	CapAgentControlHold    = "agent_control:hold"
	CapAgentControlRelease = "agent_control:release"
	// CapAgentControlDelegate lets a service name the person it acts for.
	CapAgentControlDelegate = "agent_control:delegate"
	CapAgentControlRead     = "agent_control:read"
)

// Policy administration capabilities.
const (
	CapPolicyRead = "policy:read"
	// CapPolicyOperate allows delegated changes, limited by
	// ValidateDelegatedChange.
	CapPolicyOperate = "policy:operate"
	// CapPolicySuperAdmin allows any policy change.
	CapPolicySuperAdmin = "policy:super_admin"
)

// Policy defines coarse group memberships and Flow capability rules loaded from HuJSON.
// Top-level keys owned by other services (such as "channels", "hive", or "nexus")
// are ignored.
type Policy struct {
	Groups map[string][]string `json:"groups"`
	Flow   []Rule              `json:"flow"`
}

// ProjectRef is a project as policy rules see it: rules may name it by ID or by
// name, so both always travel together. The zero value stands for a global
// operation or a project that could not be loaded; only "*" rules match it. A
// ref with only a Name is a name that no project has (any more).
type ProjectRef struct {
	ID   string
	Name string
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
// is "*", "self", a project ID (prj_..., exact only) or a project name, which
// may be a path.Match pattern. The capability "*" stands for all of them, but
// for privileged ones only if Project is "*". A
// principal is a subject or username, "group:<name>", "*" for every caller, or
// "<prefix>*" for every subject (never username) starting with prefix.
type Rule struct {
	ID           string   `json:"id,omitempty"`
	Description  string   `json:"description,omitempty"`
	Project      string   `json:"project"`
	Principals   []string `json:"principals"`
	Capabilities []string `json:"capabilities"`
}

// Parse parses and validates a HuJSON or JSON policy document.
// Unknown top-level keys are ignored so a single shared permissions.hujson
// can hold sections for multiple WorkFort services. Fields inside "groups"
// and "flow" rules are strictly validated.
func Parse(data []byte) (*Policy, error) {
	std, err := hujson.Standardize(data)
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
	return p, nil
}

// Validate checks group names, members, and rules.
func (p *Policy) Validate() error {
	for gName, members := range p.Groups {
		if strings.TrimSpace(gName) == "" {
			return fmt.Errorf("groups: empty group name")
		}
		for i, m := range members {
			if strings.TrimSpace(m) == "" {
				return fmt.Errorf("groups[%q][%d]: empty member", gName, i)
			}
		}
	}

	ids := make(map[string]struct{}, len(p.Flow))
	for i, rule := range p.Flow {
		if rule.ID != "" {
			if _, dup := ids[rule.ID]; dup {
				return fmt.Errorf("flow[%d]: duplicate rule id %q", i, rule.ID)
			}
			ids[rule.ID] = struct{}{}
		}
		if strings.TrimSpace(rule.Project) == "" {
			return fmt.Errorf("flow[%d]: project pattern is required", i)
		}
		if rule.Project != "*" && rule.Project != "self" {
			if _, err := path.Match(rule.Project, "probe"); err != nil {
				return fmt.Errorf("flow[%d]: invalid project glob %q: %w", i, rule.Project, err)
			}
		}
		if len(rule.Principals) == 0 {
			return fmt.Errorf("flow[%d]: principals must not be empty", i)
		}
		for j, pr := range rule.Principals {
			pr = strings.TrimSpace(pr)
			if pr == "" {
				return fmt.Errorf("flow[%d].principals[%d]: principal must not be empty", i, j)
			}
			if strings.HasPrefix(pr, "group:") && strings.TrimSpace(strings.TrimPrefix(pr, "group:")) == "" {
				return fmt.Errorf("flow[%d].principals[%d]: group name must not be empty", i, j)
			}
		}
		if len(rule.Capabilities) == 0 {
			return fmt.Errorf("flow[%d]: capabilities must not be empty", i)
		}
		for j, capName := range rule.Capabilities {
			if capName == "*" {
				continue
			}
			if _, ok := KnownCapabilities[capName]; !ok {
				return fmt.Errorf("flow[%d].capabilities[%d]: unknown capability %q", i, j, capName)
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
//   - Any other pattern matches the target's name via path.Match, never its ID.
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
		if !matchProject(rule.Project, target, caller) {
			continue
		}
		if !rule.gives(capability) {
			continue
		}
		if matchesPrincipal(rule.Principals, subject, username, groupSet) {
			return true
		}
	}
	return false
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
		if rule.Project != "self" && !matchProject(rule.Project, target, ProjectRef{}) || !rule.gives(capability) {
			continue
		}
		for _, entry := range rule.Principals {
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
	for _, r := range p.Flow {
		// Before the project is replaced: it decides what "*" gives.
		if !r.gives(capability) {
			continue
		}
		target := caller
		if r.Project != "self" {
			// One rule at a time, with its project out of the way.
			r.Project = "*"
		}
		one := Policy{Groups: p.Groups, Flow: []Rule{r}}
		if one.Can(subject, username, tokenGroups, capability, target, caller) {
			return true
		}
	}
	return false
}

func matchProject(pattern string, target, caller ProjectRef) bool {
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

// everyProject reports whether r is for all projects, and for operations that
// belong to none.
func (r Rule) everyProject() bool { return r.Project == "*" }

// gives reports whether r lists want, or a capability that includes it. "*"
// includes every capability in a rule for all projects. In any other rule
// ("self" too) it never includes a privileged one: that has to be named.
func (r Rule) gives(want string) bool {
	for _, c := range r.Capabilities {
		if c == want || c == "*" && (r.everyProject() || !sharedByCapability[want].privileged) {
			return true
		}
		switch want {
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

func matchesPrincipal(principals []string, subject, username string, groupSet map[string]struct{}) bool {
	for _, entry := range principals {
		switch kind, name := classify(entry); kind {
		case entryAny:
			return true
		case entryGroup:
			if _, ok := groupSet[name]; ok {
				return true
			}
		case entryPrefix:
			// Subject only: people may choose their own username.
			if strings.HasPrefix(subject, name) {
				return true
			}
		case entryExact:
			if (subject != "" && name == subject) || (username != "" && name == username) {
				return true
			}
		}
	}
	return false
}
