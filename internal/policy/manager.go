// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Provider supplies the active policy. A nil result means policy enforcement
// is off (local development).
type Provider interface {
	Current() *Policy
}

var (
	_ Provider = (*Reloader)(nil)
	_ Provider = (*Manager)(nil)
)

// Policy sources reported by Manager.Snapshot.
const (
	SourceDatabase = "database"
	SourceFile     = "file"
	SourceEmpty    = "empty"
)

// Revision sources.
const (
	RevisionImport   = "import"
	RevisionAPI      = "api"
	RevisionRollback = "rollback"
	RevisionAdminCLI = "admin_cli"
	// RevisionSeed marks the policy of a local-mode seed, whose rules also say
	// which workers it provisioned. A seeded --policy-file is not one.
	RevisionSeed           = "seed"
	RevisionPolicyFileSeed = "policy_file_seed"
)

// Store is the persistence Manager needs.
type Store interface {
	domain.PolicyStore
	GetProject(ctx context.Context, id string) (*domain.Project, error)
	GetProjectByName(ctx context.Context, name string) (*domain.Project, error)
	GetInstance(ctx context.Context, id string) (*domain.WorkflowInstance, error)
	GetInstanceByKey(ctx context.Context, key string) (*domain.WorkflowInstance, error)
	RecordAuditEvent(ctx context.Context, e *domain.AuditEvent) error
}

// Caller identifies who is changing the policy.
type Caller struct {
	Name     string // recorded as the revision's actor
	Subject  string
	Username string
	Groups   []string
	// External callers are never bootstrap admins.
	External bool
	// Offline marks direct database access (flow admin), which is trusted.
	Offline bool
}

// Change describes one policy write.
type Change struct {
	Caller  Caller
	Source  string
	Comment string
	// Expected, when set, must equal the latest revision (0 = none yet).
	Expected *int64
}

// Snapshot is the active policy and where it came from.
type Snapshot struct {
	Policy   *Policy
	Revision int64
	Source   string
	SHA256   string
}

type dbState struct {
	policy   *Policy
	revision int64
	sha      string
}

// Manager serves the database policy when one exists, falling back to the
// --policy-file reloader, and applies all runtime policy changes. It assumes
// a single daemon writes the database; call Refresh after outside writes.
type Manager struct {
	store     Store
	file      *Reloader
	bootstrap []string
	db        atomic.Pointer[dbState]
	mu        sync.Mutex
}

// NewManager loads the latest database revision, if any. file may be nil.
func NewManager(ctx context.Context, store Store, file *Reloader, bootstrapAdmins []string) (*Manager, error) {
	m := &Manager{store: store, file: file}
	for _, a := range bootstrapAdmins {
		if a = strings.TrimSpace(a); a != "" {
			m.bootstrap = append(m.bootstrap, a)
		}
	}
	if err := m.load(ctx); err != nil {
		return nil, err
	}
	if m.db.Load() == nil && file.Current() != nil {
		m.logUnknownProjects(ctx, file.Current(), file.path)
	}
	if m.db.Load() != nil && file != nil {
		logFileIgnored(file.path)
	}
	return m, nil
}

func (m *Manager) load(ctx context.Context) error {
	rev, err := m.store.GetLatestPolicyRevision(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load policy revision: %w", err)
	}
	pol, err := FromRevision(rev)
	if err != nil {
		return err
	}
	if cur := m.db.Load(); cur == nil || cur.revision != rev.Revision {
		source := fmt.Sprintf("policy revision %d", rev.Revision)
		pol.warnLoaded(source)
		m.logUnknownProjects(ctx, pol, source)
	}
	m.db.Store(&dbState{policy: pol, revision: rev.Revision, sha: rev.SHA256})
	return nil
}

// Refresh re-reads the database, or the policy file while the database is empty.
func (m *Manager) Refresh(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(ctx); err != nil {
		return err
	}
	if m.db.Load() == nil && m.file != nil {
		if err := m.file.Reload(); err != nil {
			return err
		}
		m.logUnknownProjects(ctx, m.file.Current(), m.file.path)
	}
	return nil
}

// UnknownProjects describes every rule of p that names the ID of no existing
// project. Such a rule grants nothing.
func (m *Manager) UnknownProjects(ctx context.Context, p *Policy) ([]string, error) {
	if p == nil {
		return nil, nil
	}
	var out []string
	missing := map[string]bool{}
	for i, r := range p.Flow {
		if !domain.LooksLikeProjectID(r.Project) {
			continue
		}
		gone, checked := missing[r.Project]
		if !checked {
			_, err := m.store.GetProject(ctx, r.Project)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return nil, fmt.Errorf("look up project %s: %w", r.Project, err)
			}
			gone = err != nil
			missing[r.Project] = gone
		}
		if gone {
			out = append(out, fmt.Sprintf("flow[%d] (id %q): no project has the ID %q; a rule by ID must give it exactly, without a pattern", i, r.ID, r.Project))
		}
	}
	return out, nil
}

// UnknownInstances describes every entry of a rule's instances that names no
// existing instance. Such an entry grants nothing.
func (m *Manager) UnknownInstances(ctx context.Context, p *Policy) ([]string, error) {
	if p == nil {
		return nil, nil
	}
	var out []string
	for i, r := range p.Flow {
		for _, entry := range r.Instances {
			get := m.store.GetInstanceByKey
			if domain.LooksLikeInstanceID(entry) {
				get = m.store.GetInstance
			}
			_, err := get(ctx, entry)
			if errors.Is(err, domain.ErrNotFound) {
				out = append(out, fmt.Sprintf("flow[%d] (id %q): no instance has the ID or key %q", i, r.ID, entry))
			} else if err != nil {
				return out, fmt.Errorf("look up instance %s: %w", entry, err)
			}
		}
	}
	return out, nil
}

// ResolveInstances returns a copy of p in which every instance key in a rule is
// replaced by the instance's ID, so that a rule stays with its instance when
// the key changes. Entries that name no instance stay as written.
func (m *Manager) ResolveInstances(ctx context.Context, p *Policy) (*Policy, error) {
	if p == nil {
		return nil, nil
	}
	out := p.Clone()
	for i := range out.Flow {
		r := &out.Flow[i]
		var refs []string
		for _, ref := range r.Instances {
			ref, err := m.instanceID(ctx, ref)
			if err != nil {
				return nil, err
			}
			// A rule can name one instance by both its ID and its key.
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
		r.Instances = refs
	}
	return out, nil
}

// instanceID returns the ID of the instance that ref names, or ref if there is
// none.
func (m *Manager) instanceID(ctx context.Context, ref string) (string, error) {
	if domain.LooksLikeInstanceID(ref) {
		return ref, nil
	}
	inst, err := m.store.GetInstanceByKey(ctx, ref)
	if errors.Is(err, domain.ErrNotFound) {
		return ref, nil
	}
	if err != nil {
		return "", fmt.Errorf("look up instance %s: %w", ref, err)
	}
	return inst.ID, nil
}

// unknownTargets describes the projects and instances that p names and that
// do not exist.
func (m *Manager) unknownTargets(ctx context.Context, p *Policy) ([]string, error) {
	projects, err := m.UnknownProjects(ctx, p)
	instances, instErr := m.UnknownInstances(ctx, p)
	return append(projects, instances...), errors.Join(err, instErr)
}

// Warnings describes the rules of p that a person should look at: those for
// projects or instances that do not exist, those that grant to everyone, and
// those that grant a protected capability to a team.
func (m *Manager) Warnings(ctx context.Context, p *Policy) ([]string, error) {
	unknown, err := m.unknownTargets(ctx, p)
	return slices.Concat(unknown, p.WildcardWarnings(), p.PrivilegedTeamWarnings()), err
}

func (m *Manager) logUnknownProjects(ctx context.Context, p *Policy, source string) {
	warnings, err := m.unknownTargets(ctx, p)
	if err != nil {
		log.Warn("could not check the projects and instances in the policy", "source", source, "err", err)
	}
	for _, w := range warnings {
		log.Warn("policy rule grants nothing", "source", source, "rule", w)
	}
}

// BootstrapAdmins returns the principals that always hold every capability.
func (m *Manager) BootstrapAdmins() []string { return slices.Clone(m.bootstrap) }

// Configured reports whether the database or the policy file holds a policy.
// Without one, Current is empty when there are bootstrap admins, else nil.
func (m *Manager) Configured() bool {
	return m != nil && (m.db.Load() != nil || m.file.Current() != nil)
}

// Current returns the active policy, or nil when nothing configures one.
func (m *Manager) Current() *Policy {
	if m == nil {
		return nil
	}
	// Called on every authorization check, so no hashing here.
	if s := m.db.Load(); s != nil {
		return s.policy
	}
	if p := m.file.Current(); p != nil {
		return p
	}
	if len(m.bootstrap) > 0 {
		return &Policy{}
	}
	return nil
}

// Snapshot returns the active policy with its source.
func (m *Manager) Snapshot() Snapshot {
	if s := m.db.Load(); s != nil {
		return Snapshot{Policy: s.policy, Revision: s.revision, Source: SourceDatabase, SHA256: s.sha}
	}
	if p := m.file.Current(); p != nil {
		_, _, sum, err := encode(p)
		if err != nil {
			sum = ""
		}
		return Snapshot{Policy: p, Source: SourceFile, SHA256: sum}
	}
	return Snapshot{Policy: m.Current(), Source: SourceEmpty}
}

// writeKind says who may make a write and what is checked.
type writeKind int

const (
	// writeWhole replaces the whole policy and requires policy:super_admin.
	writeWhole writeKind = iota
	// writeEdit changes the database policy and requires policy:operate.
	writeEdit
	// writeShared is a write of the shared policy API: it requires
	// policy:operate and runs the tests in the document.
	writeShared
	// writeSharedWhole is writeShared that requires policy:super_admin.
	writeSharedWhole
)

// superOnly reports whether the write requires policy:super_admin.
func (k writeKind) superOnly() bool { return k == writeWhole || k == writeSharedWhole }

// runsTests reports whether the tests in the document must pass.
func (k writeKind) runsTests() bool { return k == writeShared || k == writeSharedWhole }

// Replace swaps in a whole document (PUT and import). Requires
// policy:super_admin. While the file is active, only a super admin may write,
// with this or SaveDraft.
func (m *Manager) Replace(ctx context.Context, c Change, next *Policy) (*domain.PolicyRevision, error) {
	return saved(m.apply(ctx, c, writeWhole, func(*Policy) (*proposal, error) { return propose(next), nil }))
}

// Rollback re-commits an earlier revision as the newest one. Requires
// policy:super_admin.
func (m *Manager) Rollback(ctx context.Context, c Change, revision int64) (*domain.PolicyRevision, error) {
	c.Source = RevisionRollback
	return saved(m.apply(ctx, c, writeWhole, func(*Policy) (*proposal, error) {
		rev, err := m.store.GetPolicyRevision(ctx, revision)
		if err != nil {
			return nil, err
		}
		p, err := FromRevision(rev)
		if err != nil {
			return nil, err
		}
		pr := propose(p)
		pr.rolledBackFrom = &rev.Revision
		return pr, nil
	}))
}

// Mutate edits a copy of the database policy. Requires policy:operate, and
// callers without policy:super_admin are limited by checkDelegated.
func (m *Manager) Mutate(ctx context.Context, c Change, edit func(*Policy) error) (*domain.PolicyRevision, error) {
	return saved(m.apply(ctx, c, writeEdit, func(before *Policy) (*proposal, error) {
		next := before.Clone()
		if err := edit(next); err != nil {
			return nil, err
		}
		next.source = nil // edit it instead
		return propose(next), nil
	}))
}

// apply saves what build proposes. If the report is not valid, nothing is saved
// and the revision is nil.
func (m *Manager) apply(ctx context.Context, c Change, kind writeKind, build func(before *Policy) (*proposal, error)) (*domain.PolicyRevision, *policyv1.ValidationReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Authorize and diff against the stored revision, then append on top of
	// exactly that revision.
	if err := m.load(ctx); err != nil {
		return nil, nil, err
	}
	snap := m.Snapshot()
	before := snap.Policy
	super := c.Caller.Offline
	if !c.Caller.Offline {
		if before == nil {
			return nil, nil, fmt.Errorf("%w: no policy is active; set --bootstrap-admin or run `flow admin policy import`", domain.ErrInvalidState)
		}
		super = m.can(before, c.Caller, CapPolicySuperAdmin)
		need := CapPolicyOperate
		if kind.superOnly() {
			need = CapPolicySuperAdmin
		}
		if !super && (kind.superOnly() || !m.can(before, c.Caller, CapPolicyOperate)) {
			return nil, nil, fmt.Errorf("%w: principal %s lacks %s", domain.ErrPermissionDenied, c.Caller.Name, need)
		}
	}
	if kind == writeEdit && snap.Source == SourceFile {
		return nil, nil, fmt.Errorf("%w: policy is served from --policy-file; run `flow policy import` first", domain.ErrInvalidState)
	}
	if c.Expected != nil && *c.Expected != snap.Revision {
		return nil, nil, fmt.Errorf("%w: policy revision conflict (expected %d, latest %d)", domain.ErrInvalidState, *c.Expected, snap.Revision)
	}
	if before == nil {
		before = &Policy{}
	}
	// Resolved like next below: otherwise replacing a key in a protected rule
	// would count as a change that a delegated operator may not make.
	before, err := m.ResolveInstances(ctx, before)
	if err != nil {
		return nil, nil, err
	}

	pr, err := build(before)
	if err != nil {
		return nil, nil, err
	}
	report, err := m.review(ctx, before, pr, kind.runsTests())
	if err != nil {
		return nil, nil, err
	}
	if !super && slices.ContainsFunc(report.GetIssues(), func(i *policyv1.ValidationIssue) bool { return i.GetCode() == codeGlobalOnly }) {
		// Not even a valid rule would be theirs to make.
		return nil, nil, fmt.Errorf("%w: only %s may change who holds a privileged permission", domain.ErrPermissionDenied, CapPolicySuperAdmin)
	}
	next := pr.policy
	if pr.ready && !super {
		if err := m.checkDelegated(snap.Source, before, next, c.Caller); err != nil {
			return nil, nil, err
		}
	}
	if !report.GetValid() {
		return nil, report, nil
	}

	groupsJSON, rulesJSON, sum, err := encode(next)
	if err != nil {
		return nil, nil, err
	}
	rev, err := m.store.AppendPolicyRevision(ctx, snap.Revision, &domain.PolicyRevision{
		GroupsJSON: groupsJSON, RulesJSON: rulesJSON, Source: c.Source,
		Actor: c.Caller.Name, Comment: c.Comment, SHA256: sum,
		Document: string(next.source), RolledBackFrom: pr.rolledBackFrom,
	})
	if err != nil {
		return nil, nil, err
	}
	m.db.Store(&dbState{policy: next, revision: rev.Revision, sha: rev.SHA256})
	m.audit(ctx, rev, snap.Revision)
	next.logWildcards(fmt.Sprintf("policy revision %d", rev.Revision))
	m.logUnknownProjects(ctx, next, fmt.Sprintf("policy revision %d", rev.Revision))
	return rev, report, nil
}

// checkDelegated returns why caller, who has only policy:operate, may not
// replace before, which came from source, with next. Every way to change the
// policy uses it.
func (m *Manager) checkDelegated(source string, before, next *Policy, caller Caller) error {
	if source == SourceFile {
		return fmt.Errorf("%w: only %s may replace a policy that is served from --policy-file", domain.ErrPermissionDenied, CapPolicySuperAdmin)
	}
	if err := ValidateDelegatedChange(before, next, m.bootstrap, caller); err != nil {
		return err
	}
	return sameOtherKeys(before, next)
}

func (m *Manager) can(p *Policy, c Caller, capability string) bool {
	return !c.External && IsBootstrapAdmin(m.bootstrap, c.Subject, c.Username) ||
		p.Can(c.Subject, c.Username, c.Groups, capability, ProjectRef{}, ProjectRef{})
}

// IsBootstrapAdmin reports whether subject or username is a bootstrap admin.
func IsBootstrapAdmin(admins []string, subject, username string) bool {
	return (subject != "" && slices.Contains(admins, subject)) ||
		(username != "" && slices.Contains(admins, username))
}

func (m *Manager) audit(ctx context.Context, rev *domain.PolicyRevision, previous int64) {
	e, err := revisionEvent(rev, previous)
	if err == nil {
		err = m.store.RecordAuditEvent(ctx, e)
	}
	if err != nil {
		log.Error("record policy audit event", "revision", rev.Revision, "err", err)
	}
}

// FirstRevision builds policy revision 1 and its audit event, for stores that
// write both together. It keeps the document that p was parsed from, and only
// adds missing rule IDs to it.
func FirstRevision(p *Policy, source, actor, comment string) (*domain.PolicyRevision, *domain.AuditEvent, error) {
	next := p.Clone()
	next.normalize()
	if err := next.ValidateForWrite(); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	groupsJSON, rulesJSON, sum, err := encode(next)
	if err != nil {
		return nil, nil, err
	}
	var document []byte
	if len(next.source) > 0 {
		document, err = pinSource(next.source, next, func(ref string) (string, error) { return ref, nil })
	} else {
		document, _, err = updateSource(nil, next, modeledKeys)
	}
	if err != nil {
		return nil, nil, err
	}
	rev := &domain.PolicyRevision{
		Revision: 1, Document: string(document), GroupsJSON: groupsJSON, RulesJSON: rulesJSON,
		Source: source, Actor: actor, Comment: comment, SHA256: sum,
	}
	e, err := revisionEvent(rev, 0)
	return rev, e, err
}

func revisionEvent(rev *domain.PolicyRevision, previous int64) (*domain.AuditEvent, error) {
	typ := domain.AuditEventPolicyUpdated
	switch rev.Source {
	case RevisionImport, RevisionAdminCLI, RevisionSeed, RevisionPolicyFileSeed:
		typ = domain.AuditEventPolicyImported
	case RevisionRollback:
		typ = domain.AuditEventPolicyRolledBack
	}
	payload, err := json.Marshal(map[string]any{
		"actor": rev.Actor, "source": rev.Source, "previous_revision": previous,
		"revision": rev.Revision, "sha256": rev.SHA256,
	})
	if err != nil {
		return nil, fmt.Errorf("encode policy audit event: %w", err)
	}
	return &domain.AuditEvent{Type: typ, AgentName: rev.Actor, Payload: payload}, nil
}

// Clone returns a deep copy.
func (p *Policy) Clone() *Policy {
	out := &Policy{Groups: map[string][]string{}, Flow: []Rule{}}
	if p == nil {
		return out
	}
	for g, members := range p.Groups {
		out.Groups[g] = slices.Clone(members)
	}
	for _, r := range p.Flow {
		r.Principals = slices.Clone(r.Principals)
		r.Instances = slices.Clone(r.Instances)
		r.Capabilities = slices.Clone(r.Capabilities)
		out.Flow = append(out.Flow, r)
	}
	// Never changed in place.
	out.source, out.tests, out.testIssues, out.teams = p.source, p.tests, p.testIssues, p.teams
	return out
}

// NewRuleID returns an unused stable rule identifier.
func NewRuleID() string {
	return "polr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
}

// normalize sorts and dedupes group members and gives every rule an ID.
func (p *Policy) normalize() {
	for g, members := range p.Groups {
		p.Groups[g] = append([]string{}, uniqueSorted(members)...)
	}
	for i := range p.Flow {
		if p.Flow[i].ID == "" {
			p.Flow[i].ID = NewRuleID()
		}
	}
}

func encode(p *Policy) (groups, rules json.RawMessage, sum string, err error) {
	c := p.Clone()
	if groups, err = json.Marshal(c.Groups); err != nil {
		return nil, nil, "", fmt.Errorf("encode groups: %w", err)
	}
	if rules, err = json.Marshal(c.Flow); err != nil {
		return nil, nil, "", fmt.Errorf("encode rules: %w", err)
	}
	doc, err := json.Marshal(c)
	if err != nil {
		return nil, nil, "", fmt.Errorf("encode policy: %w", err)
	}
	h := sha256.Sum256(doc)
	return groups, rules, hex.EncodeToString(h[:]), nil
}

// FromRevision decodes a stored revision.
func FromRevision(rev *domain.PolicyRevision) (*Policy, error) {
	doc, err := json.Marshal(map[string]json.RawMessage{"groups": rev.GroupsJSON, "flow": rev.RulesJSON})
	if err != nil {
		return nil, fmt.Errorf("decode policy revision %d: %w", rev.Revision, err)
	}
	p, err := Parse(doc)
	if err != nil {
		return nil, fmt.Errorf("decode policy revision %d: %w", rev.Revision, err)
	}
	p.source, p.tests, p.testIssues = nil, nil, nil
	if rev.Document != "" {
		p.setSource([]byte(rev.Document))
	}
	return p, nil
}
