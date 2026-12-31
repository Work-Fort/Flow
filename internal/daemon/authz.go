// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// AuthzService enforces policy authorization across REST, webhook, and MCP
// handlers. While no policy is active, checks are skipped (local dev
// fallback), unless a policy is required: then only bootstrap admins pass.
type AuthzService struct {
	store     domain.Store
	policy    policy.Provider
	bootstrap []string
	// external are the namespaces of the additional OIDC issuers.
	external []flowauth.Namespace
	// externalIssuers are the same namespaces by the exact issuer.
	externalIssuers map[string]flowauth.Namespace
	required        bool
	// teams is Hive's team directory, or nil.
	teams       domain.TeamDirectory
	policyTeams policyTeams
	// principals is Hive's principal directory, or nil, and services are the
	// configured service principals: names that GuardKeyIdentity knows.
	principals domain.PrincipalDirectory
	services   []string
	// issuer is the main OIDC issuer, whose subjects and usernames the policy
	// names, or empty.
	issuer string
}

// NewAuthzService creates an AuthzService backed by store and pol.
// bootstrapAdmins hold every capability whatever the policy says.
func NewAuthzService(store domain.Store, pol policy.Provider, bootstrapAdmins ...string) *AuthzService {
	return &AuthzService{store: store, policy: pol, bootstrap: bootstrapAdmins}
}

// WithExternalNamespaces sets the namespaces of the additional OIDC issuers,
// whose names GuardKeyIdentity protects. Returns a for chaining.
func (a *AuthzService) WithExternalNamespaces(ns []flowauth.Namespace) *AuthzService {
	a.external = ns
	return a
}

// WithExternalIssuers sets the namespace of each additional OIDC issuer, by its
// exact iss claim, for people that a service names by issuer and subject.
// Returns a for chaining.
func (a *AuthzService) WithExternalIssuers(byIssuer map[string]flowauth.Namespace) *AuthzService {
	a.externalIssuers = byIssuer
	return a
}

// WithTeamDirectory sets where the members and projects of a team are read, for
// reading team milestones and for "team:<slug>" principals. Returns a for chaining.
func (a *AuthzService) WithTeamDirectory(d domain.TeamDirectory) *AuthzService {
	a.teams = d
	return a
}

// WithKnownPrincipals sets Hive's principal directory (nil without Hive) and
// the configured service principals, for GuardKeyIdentity. Returns a for
// chaining.
func (a *AuthzService) WithKnownPrincipals(dir domain.PrincipalDirectory, services []string) *AuthzService {
	a.principals, a.services = dir, services
	return a
}

// isExternalName reports whether name is in an additional issuer's namespace.
func (a *AuthzService) isExternalName(name string) bool {
	return ownedName(a.external, name)
}

func ownedName(external []flowauth.Namespace, name string) bool {
	return slices.ContainsFunc(external, func(n flowauth.Namespace) bool { return n.OwnsName(name) })
}

// ownUsername reports whether an external caller's username is marked as such by
// its prefix, or is the subject itself, as for an API key. Any other one may
// equal an internal name.
func ownUsername(external []flowauth.Namespace, subject, username string) bool {
	return username == subject && ownedName(external, username) ||
		slices.ContainsFunc(external, func(n flowauth.Namespace) bool { return n.OwnsUsername(subject, username) })
}

// policyUsername is the username by which the policy may match id: none for an
// external caller whose username could be an internal one. Every check of a
// caller against the policy uses it.
func (a *AuthzService) policyUsername(id flowauth.Identity) string {
	if id.External && !ownUsername(a.external, id.Subject, id.Username) {
		return ""
	}
	return id.Username
}

// unprefixedUsernames reports whether an additional issuer gives its people
// usernames that look like internal ones.
func (a *AuthzService) unprefixedUsernames() bool {
	return slices.ContainsFunc(a.external, func(n flowauth.Namespace) bool { return n.UsernamePrefix == "" })
}

// isBootstrapAdmin reports whether id is a bootstrap admin, which an external
// caller never is.
func (a *AuthzService) isBootstrapAdmin(id flowauth.Identity) bool {
	return !id.External && policy.IsBootstrapAdmin(a.bootstrap, id.Subject, id.Username)
}

func (a *AuthzService) isExternalGroup(group string) bool {
	return slices.ContainsFunc(a.external, func(n flowauth.Namespace) bool { return n.OwnsGroup(group) })
}

// WithRequirePolicy makes a missing policy deny everything except to bootstrap
// admins, instead of allowing everything. Returns a for chaining.
func (a *AuthzService) WithRequirePolicy(required bool) *AuthzService {
	a.required = required
	return a
}

func (a *AuthzService) current() *policy.Policy {
	if a == nil {
		return nil
	}
	var p *policy.Policy
	if a.policy != nil {
		p = a.policy.Current()
	}
	if p == nil && a.required {
		return &policy.Policy{} // grants nothing
	}
	return p
}

// PolicyMissing reports whether a policy is required but none is configured.
func (a *AuthzService) PolicyMissing() bool {
	if a == nil || !a.required {
		return false
	}
	if a.policy == nil {
		return true
	}
	if m, ok := a.policy.(interface{ Configured() bool }); ok {
		return !m.Configured()
	}
	return a.policy.Current() == nil
}

// denyWithoutPolicy refuses every request but a bootstrap admin's while a
// required policy is missing, also on routes that ask for no capability (such
// as the caller's own schedules). It runs behind the auth middleware.
func (a *AuthzService) denyWithoutPolicy(next http.Handler) http.Handler {
	if a == nil || !a.required {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.PolicyMissing() {
			id, ok := flowauth.IdentityFromContext(r.Context())
			if !ok || !a.isBootstrapAdmin(id) {
				writeJSONError(w, http.StatusForbidden, "no authorization policy is active, and this server requires one")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// PolicyActive reports whether a policy governs authorization.
func (a *AuthzService) PolicyActive() bool {
	return a.current() != nil
}

// Authorize checks whether the authenticated caller in ctx holds capability on
// target (empty for global operations). Returns nil immediately when no
// policy is active.
func (a *AuthzService) Authorize(ctx context.Context, capability string, target policy.ProjectRef) error {
	pol := a.current()
	if pol == nil {
		return nil
	}
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok {
		return fmt.Errorf("%w: missing authenticated identity", domain.ErrPermissionDenied)
	}
	if !a.allows(a.policyFor(ctx, pol, id), id, capability, target, a.resolveCallerProject(ctx, id)) {
		return fmt.Errorf("%w: principal %s lacks %s", domain.ErrPermissionDenied, id.CanonicalName(), capability)
	}
	return nil
}

// AuthorizeAnywhere is Authorize for data that belongs to no project: the
// caller must hold capability on at least one project.
func (a *AuthzService) AuthorizeAnywhere(ctx context.Context, capability string) error {
	return a.authorizeAnywhere(ctx, capability, a.current())
}

// AuthorizeAnyProject is AuthorizeAnywhere without the rules for some
// instances: the caller must hold capability on at least one whole project.
func (a *AuthzService) AuthorizeAnyProject(ctx context.Context, capability string) error {
	return a.authorizeAnywhere(ctx, capability, a.current().WithoutInstanceRules())
}

func (a *AuthzService) authorizeAnywhere(ctx context.Context, capability string, pol *policy.Policy) error {
	if pol == nil {
		return nil
	}
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok {
		return fmt.Errorf("%w: missing authenticated identity", domain.ErrPermissionDenied)
	}
	if !a.isBootstrapAdmin(id) &&
		!a.policyFor(ctx, pol, id).CanAnywhere(id.Subject, a.policyUsername(id), id.Groups, capability, a.resolveCallerProject(ctx, id)) {
		return fmt.Errorf("%w: principal %s lacks %s on every project", domain.ErrPermissionDenied, id.CanonicalName(), capability)
	}
	return nil
}

// AuthorizeGateResponder checks that the person or agent with a chat handle
// may approve or reject items of an instance, as POST /v1/items/{id}/approve
// would for them. The handle is compared exactly as a username. Hive's
// directory adds a person's subject, so that rules naming it apply. Groups of
// their sign-in token are unknown here: only groups of the policy count.
//
// A handle that several enabled principals have is refused. While an additional
// issuer has usernames without a prefix, a handle that the directory does not
// show to be internal counts as external, so rules by username don't match it.
func (a *AuthzService) AuthorizeGateResponder(ctx context.Context, dir domain.PrincipalDirectory, handle, instanceID string) error {
	if !a.PolicyActive() {
		return nil
	}
	who := a.handleOwner(ctx, dir, handle)
	if who.ambiguous {
		return fmt.Errorf("%w: several people or agents are called %q", domain.ErrPermissionDenied, handle)
	}
	id := flowauth.Identity{Username: handle, Subject: who.subject, External: who.external}
	return a.Authorize(flowauth.ContextWithIdentity(ctx, id), policy.CapWorkItemTransition, a.ResolveInstanceProject(ctx, instanceID))
}

// handleOwner is what Hive's directory tells about a chat handle.
type handleOwner struct {
	subject   string // of the one enabled person with exactly this username
	external  bool
	ambiguous bool // several principals have it, ignoring case; disabled people don't count, disabled agents do
}

func (a *AuthzService) handleOwner(ctx context.Context, dir domain.PrincipalDirectory, handle string) handleOwner {
	out := handleOwner{external: a.isExternalName(handle)}
	var list []domain.Principal
	if dir != nil {
		var err error
		if list, err = dir.ListPrincipals(ctx); err != nil {
			log.Warn("gate card responder checked without hive's directory", "responder", handle, "err", err)
			list = nil
		}
	}
	owners := map[string]bool{}
	internal := false
	for _, p := range list {
		if !strings.EqualFold(p.Username, handle) && !strings.EqualFold(p.Principal, handle) {
			continue
		}
		if a.isExternalName(p.Principal) {
			out.external = true
		} else {
			internal = true
		}
		// An agent without access still has its name, so it must not pass for
		// the person who shares it.
		if !p.Enabled && !strings.EqualFold(p.Kind, "agent") {
			continue
		}
		owners[p.Principal] = true
		if p.Username == handle && strings.EqualFold(p.Kind, "user") {
			out.subject = p.Principal
		}
	}
	out.external = out.external || !internal && a.unprefixedUsernames()
	out.ambiguous = len(owners) > 1
	return out
}

// allows decides a request under pol. Authorize and the policy dry-run share it.
func (a *AuthzService) allows(pol *policy.Policy, id flowauth.Identity, capability string, target, caller policy.ProjectRef) bool {
	return a.isBootstrapAdmin(id) ||
		pol.Can(id.Subject, a.policyUsername(id), id.Groups, capability, target, caller)
}

// GuardKeyIdentity limits for whom a caller without policy:super_admin may
// create a key: its holder can act as that person or agent. With policy:operate
// anyone but a super admin; else only a new identity that has no rights yet.
// Nobody may create one under the bare username of an external person: it would
// count as internal.
func (a *AuthzService) GuardKeyIdentity(ctx context.Context, principal string, project policy.ProjectRef, groups []string) error {
	pol := a.current()
	if pol != nil && a.isExternalUsername(ctx, principal) {
		return fmt.Errorf("%w: %q is the username of a person of an additional sign-in issuer; use their subject, with its prefix", domain.ErrPermissionDenied, principal)
	}
	if pol == nil || a.Authorize(ctx, policy.CapPolicySuperAdmin, policy.ProjectRef{}) == nil {
		return nil
	}
	admin := a.Authorize(ctx, policy.CapPolicyOperate, policy.ProjectRef{}) == nil
	if !admin && (a.isExternalName(principal) || slices.ContainsFunc(groups, a.isExternalGroup)) {
		return fmt.Errorf("%w: a key for a person or group of an additional sign-in issuer requires %s", domain.ErrPermissionDenied, policy.CapPolicyOperate)
	}
	pol = a.withTeams(ctx, pol)
	if pol.TeamsUnknown() {
		return fmt.Errorf("check whether %q is in a team of the policy: hive's teams can't be read", principal)
	}
	super, err := a.isSuperAdmin(ctx, pol, principal, project, groups)
	if err != nil {
		return fmt.Errorf("check whether %q is a super admin: %w", principal, err)
	}
	if super {
		return fmt.Errorf("%w: a key for a super admin or a group of super admins requires %s", domain.ErrPermissionDenied, policy.CapPolicySuperAdmin)
	}
	if admin {
		return nil
	}
	if pol.Names(principal, groups) {
		return fmt.Errorf("%w: a key for a principal or group that the policy gives rights requires %s", domain.ErrPermissionDenied, policy.CapPolicyOperate)
	}
	exists, err := a.identityExists(ctx, principal)
	if err != nil {
		return fmt.Errorf("check whether %q exists: %w", principal, err)
	}
	if exists {
		return fmt.Errorf("%w: a key for an existing identity requires %s", domain.ErrPermissionDenied, policy.CapPolicyOperate)
	}
	return nil
}

// isSuperAdmin reports whether a key for principal with these groups would be one
// of a super admin. The policy may know a person by their subject or by their
// username, so both count for either. An unreachable Hive is an error.
func (a *AuthzService) isSuperAdmin(ctx context.Context, pol *policy.Policy, principal string, project policy.ProjectRef, groups []string) (bool, error) {
	protected := policy.ProtectedGroups(pol)
	if slices.ContainsFunc(groups, func(g string) bool { return protected[strings.TrimSpace(g)] }) {
		return true, nil
	}
	super := func(name string) bool {
		return name != "" && (policy.IsProtectedPrincipal(pol, a.bootstrap, name) ||
			pol.Can(name, name, groups, policy.CapPolicySuperAdmin, policy.ProjectRef{}, project))
	}
	if super(principal) || a.principals == nil {
		return super(principal), nil
	}
	list, err := a.principals.ListPrincipals(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil // a Hive without a directory
	}
	return slices.ContainsFunc(list, func(p domain.Principal) bool {
		return (strings.EqualFold(p.Principal, principal) || strings.EqualFold(p.Username, principal)) && (super(p.Principal) || super(p.Username))
	}), err
}

// isExternalUsername reports whether name, which has no external prefix, is the
// username of an external person in Hive's directory.
func (a *AuthzService) isExternalUsername(ctx context.Context, name string) bool {
	if a.principals == nil || !a.unprefixedUsernames() || a.isExternalName(name) {
		return false
	}
	list, err := a.principals.ListPrincipals(ctx)
	if err != nil {
		log.Warn("new key isn't checked against external usernames: hive's directory can't be read", "principal", name, "err", err)
	}
	return slices.ContainsFunc(list, func(p domain.Principal) bool {
		return strings.EqualFold(p.Username, name) && a.isExternalName(p.Principal)
	})
}

// identityExists reports whether Flow or Hive knows a person, agent or service
// called name: it had a key, acted before, or is in Hive's directory. Like
// sign-in, it ignores case. An unreachable Hive is an error.
func (a *AuthzService) identityExists(ctx context.Context, name string) (bool, error) {
	if strings.HasPrefix(name, "bot_") || strings.HasPrefix(name, "system:") || containsFold(a.services, name) {
		return true, nil
	}
	if a.store != nil {
		// Revoked and expired keys count: the identity is not new.
		keys, err := a.store.ListAPIKeys(ctx)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(keys, func(k *domain.APIKey) bool { return strings.EqualFold(k.Principal, name) }) {
			return true, nil
		}
		events, err := a.store.ListAuditEventsByAgent(ctx, name)
		if err != nil || len(events) > 0 {
			return len(events) > 0, err
		}
	}
	if a.principals == nil {
		return false, nil
	}
	list, err := a.principals.ListPrincipals(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil // a Hive without a directory
	}
	return slices.ContainsFunc(list, func(p domain.Principal) bool {
		return strings.EqualFold(p.Principal, name) || strings.EqualFold(p.Username, name)
	}), err
}

// GuardProtected refuses a change of a template or instance that is marked
// protected, and any change of the mark, to callers without policy:operate.
// mark is the requested value of the mark, or nil to leave it.
func (a *AuthzService) GuardProtected(ctx context.Context, kind domain.ConfigKind, ref string, protected bool, mark *bool) error {
	if a == nil || !protected && (mark == nil || !*mark) {
		return nil
	}
	err := a.Authorize(ctx, policy.CapPolicyOperate, policy.ProjectRef{})
	if errors.Is(err, domain.ErrPermissionDenied) {
		if !protected {
			return fmt.Errorf("%w: marking %s %q as protected requires %s", domain.ErrPermissionDenied, kind, ref, policy.CapPolicyOperate)
		}
		return fmt.Errorf("%w: %s %q is protected; changing it requires %s", domain.ErrPermissionDenied, kind, ref, policy.CapPolicyOperate)
	}
	return err
}

// AuthorizeHTTP enforces capability for raw net/http handlers (webhooks, MCP),
// writing a 403 JSON error and returning false when denied.
func (a *AuthzService) AuthorizeHTTP(w http.ResponseWriter, r *http.Request, capability string, target policy.ProjectRef) bool {
	if err := a.Authorize(r.Context(), capability, target); err != nil {
		status := http.StatusForbidden
		if errors.Is(err, domain.ErrPermissionDenied) {
			http.Error(w, `{"error":"forbidden"}`, status)
			return false
		}
		http.Error(w, `{"error":"authorization check failed"}`, http.StatusInternalServerError)
		return false
	}
	return true
}

// resolveCallerProject returns the caller's own project, for "self" rules. API
// keys and claims record a project name, never an ID.
func (a *AuthzService) resolveCallerProject(ctx context.Context, id flowauth.Identity) policy.ProjectRef {
	if id.Project != "" {
		return a.ResolveProjectByName(ctx, id.Project)
	}
	if a.store == nil {
		return policy.ProjectRef{}
	}
	for _, candidate := range []string{a.policyUsername(id), id.Subject} {
		if candidate == "" {
			continue
		}
		events, err := a.store.ListAuditEventsByAgent(ctx, candidate)
		if err != nil {
			continue
		}
		for i := len(events) - 1; i >= 0; i-- {
			switch events[i].Type {
			case domain.AuditEventAgentClaimed:
				return a.ResolveProjectByName(ctx, events[i].Project)
			case domain.AuditEventAgentReleased:
				return policy.ProjectRef{}
			}
		}
	}
	return policy.ProjectRef{}
}

// ResolveProject loads a project by ID for policy evaluation. The result is
// empty, which only "*" rules match, if projectID is empty or not found.
func (a *AuthzService) ResolveProject(ctx context.Context, projectID string) policy.ProjectRef {
	if a == nil || a.store == nil || projectID == "" {
		return policy.ProjectRef{}
	}
	p, err := a.store.GetProject(ctx, projectID)
	if err != nil {
		return policy.ProjectRef{}
	}
	return policy.RefOf(p)
}

// ResolveProjectByName loads a project by name, for records that hold a name. A
// name that looks like an ID is still only a name here. A name that no project
// has keeps matching rules by name, but has no ID; if the lookup fails, the
// result is empty.
func (a *AuthzService) ResolveProjectByName(ctx context.Context, name string) policy.ProjectRef {
	if a == nil || name == "" {
		return policy.ProjectRef{}
	}
	if a.store == nil {
		return policy.ProjectRef{Name: name}
	}
	p, err := a.store.GetProjectByName(ctx, name)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return policy.ProjectRef{Name: name}
	case err != nil:
		return policy.ProjectRef{}
	}
	return policy.RefOf(p)
}

// FindProject loads the project that a person named by ID, key or name, in
// that order: an ID wins over a key, and a key over a project that has it as
// its name. Empty input is a global operation; an unknown project is an error.
func (a *AuthzService) FindProject(ctx context.Context, idOrName string) (policy.ProjectRef, error) {
	if idOrName == "" {
		return policy.ProjectRef{}, nil
	}
	p, err := a.store.GetProject(ctx, idOrName)
	if errors.Is(err, domain.ErrNotFound) {
		p, err = a.store.GetProjectByKey(ctx, idOrName)
	}
	if errors.Is(err, domain.ErrNotFound) {
		p, err = a.store.GetProjectByName(ctx, idOrName)
	}
	if errors.Is(err, domain.ErrNotFound) {
		return policy.ProjectRef{}, fmt.Errorf("%w: no project has the ID, key or name %q", domain.ErrNotFound, idOrName)
	}
	return policy.RefOf(p), err
}

// ProjectFromRequest is FindProject for requests that may also name a project
// Flow does not know: that name keeps matching rules by name, but never by ID.
// Callers must act on the result's Name, not on the given value, so that the
// project they check is the one they use.
func (a *AuthzService) ProjectFromRequest(ctx context.Context, idOrName string) (policy.ProjectRef, error) {
	if a == nil || a.store == nil {
		return policy.ProjectRef{Name: idOrName}, nil
	}
	ref, err := a.FindProject(ctx, idOrName)
	if errors.Is(err, domain.ErrNotFound) {
		return policy.ProjectRef{Name: idOrName}, nil
	}
	return ref, err
}

// ResolveInstanceProject resolves an instance ID to its bound project, with the
// instance itself for rules limited to some instances. The project part is
// empty if unbound or missing.
func (a *AuthzService) ResolveInstanceProject(ctx context.Context, instanceID string) policy.ProjectRef {
	if a == nil || a.store == nil || instanceID == "" {
		return policy.ProjectRef{}
	}
	inst, err := a.store.GetInstance(ctx, instanceID)
	if err != nil || inst == nil {
		return policy.ProjectRef{}
	}
	return a.ResolveProject(ctx, inst.ProjectID).In(inst)
}

// findInstance returns the target for an instance that a person named by ID or
// key. A project named as well has to be the instance's own.
func (a *AuthzService) findInstance(ctx context.Context, idOrKey string, project policy.ProjectRef) (policy.ProjectRef, error) {
	inst, err := a.store.GetInstance(ctx, instanceIDOf(ctx, a.store, idOrKey))
	if err != nil {
		return policy.ProjectRef{}, fmt.Errorf("instance %q: %w", idOrKey, err)
	}
	target := a.ResolveProject(ctx, inst.ProjectID)
	if project != (policy.ProjectRef{}) && !project.Same(target) {
		return policy.ProjectRef{}, fmt.Errorf("%w: instance %q is not in the target project", domain.ErrValidation, idOrKey)
	}
	return target.In(inst), nil
}

// instanceRules returns the active policy's rules for some instances, or nil
// when it has none.
func (a *AuthzService) instanceRules() *policy.Policy {
	if pol := a.current().InstanceRules(); pol != nil && len(pol.Flow) > 0 {
		return pol
	}
	return nil
}

// instanceMatcher returns a check of whether a rule for some instances gives
// the caller capability on an instance. It looks the caller and each project
// up once.
func (a *AuthzService) instanceMatcher(ctx context.Context, capability string) func(*domain.WorkflowInstance) bool {
	pol := a.instanceRules()
	id, ok := flowauth.IdentityFromContext(ctx)
	if pol == nil || !ok {
		return func(*domain.WorkflowInstance) bool { return false }
	}
	pol = a.policyFor(ctx, pol, id)
	caller := a.resolveCallerProject(ctx, id)
	projects := map[string]policy.ProjectRef{}
	return func(inst *domain.WorkflowInstance) bool {
		project, seen := projects[inst.ProjectID]
		if !seen {
			project = a.ResolveProject(ctx, inst.ProjectID)
			projects[inst.ProjectID] = project
		}
		return pol.Can(id.Subject, a.policyUsername(id), id.Groups, capability, project.In(inst), caller)
	}
}

// byInstance returns the instances on which a rule for some instances gives the
// caller capability.
func (a *AuthzService) byInstance(ctx context.Context, capability string) ([]*domain.WorkflowInstance, error) {
	if a == nil || a.store == nil || a.instanceRules() == nil {
		return nil, nil
	}
	all, err := a.store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	matches := a.instanceMatcher(ctx, capability)
	return slices.DeleteFunc(all, func(i *domain.WorkflowInstance) bool { return !matches(i) }), nil
}

// projectInstances returns the instances of a project that the caller may read
// with capability: all of them, or those that rules for some instances give.
// It fails as Authorize on the project does when there are none of these.
func (a *AuthzService) projectInstances(ctx context.Context, store domain.Store, capability, projectID string) ([]*domain.WorkflowInstance, error) {
	denied := a.Authorize(ctx, capability, a.ResolveProject(ctx, projectID))
	if denied == nil {
		return store.ListInstancesByProject(ctx, projectID)
	}
	if !errors.Is(denied, domain.ErrPermissionDenied) {
		return nil, denied
	}
	some, err := a.byInstance(ctx, capability)
	if err != nil {
		return nil, err
	}
	some = slices.DeleteFunc(some, func(i *domain.WorkflowInstance) bool { return projectID == "" || i.ProjectID != projectID })
	if len(some) == 0 {
		return nil, denied
	}
	return some, nil
}

// ResolveWorkItemProject resolves a work item ID to its instance's bound
// project, returning an empty reference if unbound or missing.
func (a *AuthzService) ResolveWorkItemProject(ctx context.Context, workItemID string) policy.ProjectRef {
	if a == nil || a.store == nil || workItemID == "" {
		return policy.ProjectRef{}
	}
	wi, err := a.store.GetWorkItem(ctx, workItemID)
	if err != nil || wi == nil {
		return policy.ProjectRef{}
	}
	return a.ResolveInstanceProject(ctx, wi.InstanceID)
}

func requireAuthz(ctx context.Context, authz *AuthzService, capability string, target policy.ProjectRef) error {
	if authz == nil {
		return nil
	}
	if err := authz.Authorize(ctx, capability, target); err != nil {
		if errors.Is(err, domain.ErrPermissionDenied) {
			return forbidden("missing_right", err)
		}
		return mapDomainErr(err)
	}
	return nil
}

// RequireIdentity rejects a caller without an authenticated identity while a
// policy is active. List endpoints that filter per object call it first, so an
// unauthenticated caller is refused instead of getting an empty list.
func (a *AuthzService) RequireIdentity(ctx context.Context) error {
	if a == nil || !a.PolicyActive() {
		return nil
	}
	if _, ok := flowauth.IdentityFromContext(ctx); !ok {
		return fmt.Errorf("%w: missing authenticated identity", domain.ErrPermissionDenied)
	}
	return nil
}

// ReadableInstances returns the instances the caller may read with capability.
// Unbound instances are checked with an empty project, which only "*" rules
// match. Each project is resolved once.
func (a *AuthzService) ReadableInstances(ctx context.Context, capability string, instances []*domain.WorkflowInstance) []*domain.WorkflowInstance {
	if a == nil || !a.PolicyActive() {
		return instances
	}
	allowed := map[string]bool{}
	var matches func(*domain.WorkflowInstance) bool
	out := make([]*domain.WorkflowInstance, 0, len(instances))
	for _, inst := range instances {
		ok, seen := allowed[inst.ProjectID]
		if !seen {
			ok = a.Authorize(ctx, capability, a.ResolveProject(ctx, inst.ProjectID)) == nil
			allowed[inst.ProjectID] = ok
		}
		if !ok {
			// Not the whole project; maybe this instance of it.
			if matches == nil {
				matches = a.instanceMatcher(ctx, capability)
			}
			ok = matches(inst)
		}
		if ok {
			out = append(out, inst)
		}
	}
	return out
}

// ReadableWorkItems returns the items whose instance the caller may read. An
// item whose instance or project cannot be loaded is checked against the empty
// reference, which only "*" rules match.
func (a *AuthzService) ReadableWorkItems(ctx context.Context, items []*domain.WorkItem) []*domain.WorkItem {
	if a == nil || !a.PolicyActive() {
		return items
	}
	allowed := map[string]bool{}
	out := make([]*domain.WorkItem, 0, len(items))
	for _, w := range items {
		ok, seen := allowed[w.InstanceID]
		if !seen {
			ok = a.Authorize(ctx, "work_item:read", a.ResolveInstanceProject(ctx, w.InstanceID)) == nil
			allowed[w.InstanceID] = ok
		}
		if ok {
			out = append(out, w)
		}
	}
	return out
}

// requireIdentity is RequireIdentity as a Huma 403 error.
func requireIdentity(ctx context.Context, authz *AuthzService) error {
	if err := authz.RequireIdentity(ctx); err != nil {
		return huma.NewError(http.StatusForbidden, "missing authenticated identity")
	}
	return nil
}
