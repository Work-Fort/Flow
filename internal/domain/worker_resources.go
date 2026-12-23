// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Audit events of worker resources.
const (
	// AuditEventWorkerResourceOwnersChanged records new owners of a share or drive.
	AuditEventWorkerResourceOwnersChanged AuditEventType = "worker_resource_owners_changed"
	// AuditEventWorkerResourcesImported records the one-time import of owners.
	AuditEventWorkerResourcesImported AuditEventType = "worker_resources_imported"
	// AuditEventWorkerResourceScopeChanged records that an instance's
	// keep_resources_in_scope was turned off or on again.
	AuditEventWorkerResourceScopeChanged AuditEventType = "worker_resource_scope_changed"
	// AuditEventWorkerShareImplicitlyUsed records the first worker of an instance
	// that got a credential share by the implicit team rule.
	AuditEventWorkerShareImplicitlyUsed AuditEventType = "worker_share_implicitly_used"
)

// ShareRule is the rule that allows an instance's workers a share.
type ShareRule string

const (
	// ShareRuleOwner: an owner record includes the instance.
	ShareRuleOwner ShareRule = "explicit_owner"
	// ShareRuleImplicitTeam: Hive names the share for the worker's routing
	// candidate, and the routing agent is in the team that owns the project.
	ShareRuleImplicitTeam ShareRule = "implicit_team"
	// ShareRuleDefault: one of the daemon's default shares, without a record.
	ShareRuleDefault ShareRule = "default_share"
	// ShareRuleUnlimited: the instance turned keep_resources_in_scope off.
	ShareRuleUnlimited ShareRule = "unlimited"
)

// WorkerResourceKind is a kind of Nexus resource that workers use.
type WorkerResourceKind string

const (
	WorkerResourceShare WorkerResourceKind = "share"
	WorkerResourceDrive WorkerResourceKind = "drive"
)

// WorkerResourceRef names a share or drive. A share name "<parent>/*" stands
// for every account folder of that parent share, but not for the parent.
type WorkerResourceRef struct {
	Kind WorkerResourceKind `json:"kind"`
	Name string             `json:"name"`
}

func (r WorkerResourceRef) String() string { return string(r.Kind) + ":" + r.Name }

// Validate checks the kind and the form of the name.
func (r WorkerResourceRef) Validate() error {
	if r.Name == "" || strings.ContainsAny(r.Name, " \t\r\n,=") {
		return fmt.Errorf("%w: the name must not be empty or contain spaces, commas or equals signs", ErrValidation)
	}
	switch r.Kind {
	case WorkerResourceShare:
		if parent, _ := strings.CutSuffix(r.Name, "/*"); strings.Contains(parent, "*") || parent == "" {
			return fmt.Errorf("%w: * may only stand for all folders of a share, as in share:<name>/*", ErrValidation)
		}
	case WorkerResourceDrive:
		if strings.Contains(r.Name, "*") {
			return fmt.Errorf("%w: a drive name must not contain *", ErrValidation)
		}
	default:
		return fmt.Errorf("%w: unknown kind %q (want share or drive)", ErrValidation, r.Kind)
	}
	return nil
}

// ParseWorkerResourceRef reads share:<name> or drive:<name>.
func ParseWorkerResourceRef(s string) (WorkerResourceRef, error) {
	kind, name, ok := strings.Cut(s, ":")
	if !ok {
		return WorkerResourceRef{}, fmt.Errorf("%w: want share:<name> or drive:<name>", ErrValidation)
	}
	r := WorkerResourceRef{Kind: WorkerResourceKind(strings.TrimSpace(kind)), Name: strings.TrimSpace(name)}
	return r, r.Validate()
}

// WorkerResourceOwnerKind says what owns a share or drive.
type WorkerResourceOwnerKind string

const (
	WorkerResourceOwnerInstance WorkerResourceOwnerKind = "instance"
	// WorkerResourceOwnerProject stands for all instances of a project.
	WorkerResourceOwnerProject WorkerResourceOwnerKind = "project"
)

// WorkerResourceOwner is an instance or project whose workers may use a share
// or drive.
type WorkerResourceOwner struct {
	Kind WorkerResourceOwnerKind `json:"kind"`
	ID   string                  `json:"id"`
}

func (o WorkerResourceOwner) String() string { return string(o.Kind) + ":" + o.ID }

// WorkerResource records who owns a share or drive. One without owners was
// imported and waits for somebody to assign it; no worker in scope may use it.
type WorkerResource struct {
	WorkerResourceRef
	Owners    []WorkerResourceOwner
	UpdatedBy string
	UpdatedAt time.Time
}

// SortWorkerResourceOwners sorts owners and removes duplicates.
func SortWorkerResourceOwners(owners []WorkerResourceOwner) []WorkerResourceOwner {
	owners = slices.Clone(owners)
	slices.SortFunc(owners, func(a, b WorkerResourceOwner) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
	})
	return slices.Compact(owners)
}

// WorkerResources says which shares and drives the workers of one instance may
// use. The nil value allows nothing.
type WorkerResources struct {
	unlimited     bool
	allowUnowned  bool
	owned         map[WorkerResourceRef]bool // recorded resources; true: owned by the instance or its project
	assigned      map[WorkerResourceRef]bool // recorded resources that have any owner
	defaultShares []string
	profileShare  string // "" for none
}

// UnlimitedWorkerResources allows everything, for an instance that turned
// keep_resources_in_scope off.
func UnlimitedWorkerResources() *WorkerResources { return &WorkerResources{unlimited: true} }

// NewWorkerResources returns what an instance of a project (which may be "")
// may use. defaultShares are allowed unless they are recorded.
func NewWorkerResources(instanceID, projectID string, recorded []*WorkerResource, defaultShares []string) *WorkerResources {
	r := &WorkerResources{owned: map[WorkerResourceRef]bool{}, assigned: map[WorkerResourceRef]bool{}, defaultShares: defaultShares}
	for _, res := range recorded {
		r.owned[res.WorkerResourceRef] = slices.ContainsFunc(res.Owners, func(o WorkerResourceOwner) bool {
			switch o.Kind {
			case WorkerResourceOwnerInstance:
				return o.ID != "" && o.ID == instanceID
			case WorkerResourceOwnerProject:
				return o.ID != "" && o.ID == projectID
			}
			return false
		})
		r.assigned[res.WorkerResourceRef] = len(res.Owners) > 0
	}
	return r
}

// AllowUnowned returns a copy of r that also allows what nobody owns. It is
// only for checking the config of an instance that does not exist yet, and so
// cannot own anything.
func (r *WorkerResources) AllowUnowned() *WorkerResources {
	c := *r
	c.allowUnowned = true
	return &c
}

// WithProfileShare returns a copy of r that also allows share, the credential
// share that Hive named for the worker's routing candidate. Without effect if
// the account has an owner record: that decides. The caller checks the team rule.
func (r *WorkerResources) WithProfileShare(share string) *WorkerResources {
	if r == nil || !ValidCredentialShare(share) || r.RecordsAccount(share) {
		return r
	}
	c := *r
	c.profileShare = share
	return &c
}

// ImplicitShare reports whether the share is allowed only because Hive named it
// for the worker's routing candidate.
func (r *WorkerResources) ImplicitShare(name string) bool {
	return r.ShareRule(name) == ShareRuleImplicitTeam
}

// ShareRule says which rule allows the instance the share, or "" if none does.
func (r *WorkerResources) ShareRule(name string) ShareRule {
	switch {
	case r.Unlimited():
		return ShareRuleUnlimited
	case r == nil || r.CheckShare(name) != nil:
		return ""
	case r.checkRecordedShare(name) != nil:
		return ShareRuleImplicitTeam
	case r.RecordsShare(name):
		return ShareRuleOwner
	}
	return ShareRuleDefault
}

// RecordsShare reports whether the share has an owner record, itself or as a
// folder of <parent>/*.
func (r *WorkerResources) RecordsShare(name string) bool {
	if r == nil {
		return false
	}
	_, recorded := r.owned[WorkerResourceRef{WorkerResourceShare, name}]
	if parent, folder, ok := strings.Cut(name, "/"); ok && !recorded && ValidCredentialRef(folder) {
		_, recorded = r.owned[WorkerResourceRef{WorkerResourceShare, parent + "/*"}]
	}
	return recorded
}

// RecordsAccount reports whether the account whose credential share is share has
// an owner record, also one that names it with or without the parent share.
func (r *WorkerResources) RecordsAccount(share string) bool {
	if r == nil {
		return false
	}
	for ref := range r.owned {
		if ref.Kind == WorkerResourceShare && sameAccountShare(ref.Name, share) {
			return true
		}
	}
	return false
}

// sameAccountShare reports whether a record's name covers the account of a
// credential share. Hive and an owner record may name the same account as
// <parent>/<account> and as <account>, so a missing parent matches every one.
func sameAccountShare(record, share string) bool {
	split := func(s string) (parent, account string) {
		if parent, account, ok := strings.Cut(s, "/"); ok {
			return parent, account
		}
		return "", s
	}
	recParent, recAccount := split(record)
	parent, account := split(share)
	return (recAccount == account || recAccount == "*") && (recParent == parent || recParent == "" || parent == "")
}

// Unlimited reports whether everything is allowed.
func (r *WorkerResources) Unlimited() bool { return r != nil && r.unlimited }

// CheckShare returns ErrPermissionDenied if the instance may not use the share.
func (r *WorkerResources) CheckShare(name string) error {
	if r != nil && name != "" && name == r.profileShare {
		return nil
	}
	return r.checkRecordedShare(name)
}

// checkRecordedShare is CheckShare without the profile share.
func (r *WorkerResources) checkRecordedShare(name string) error {
	if r.Unlimited() {
		return nil
	}
	if r == nil || strings.Contains(name, "*") { // a pattern is not a share
		return resourceRefused(WorkerResourceShare, name)
	}
	ref := WorkerResourceRef{WorkerResourceShare, name}
	owned, recorded := r.owned[ref]
	assigned := r.assigned[ref]
	if parent, folder, ok := strings.Cut(name, "/"); ok && ValidCredentialRef(folder) {
		all := WorkerResourceRef{WorkerResourceShare, parent + "/*"}
		ownsAll, recordedAll := r.owned[all]
		owned, recorded, assigned = owned || ownsAll, recorded || recordedAll, assigned || r.assigned[all]
	}
	if owned || (!recorded && slices.Contains(r.defaultShares, name)) || (r.allowUnowned && !assigned) {
		return nil
	}
	return resourceRefused(WorkerResourceShare, name)
}

// CheckDrive is CheckShare for a drive. ref is the name or ID that the instance
// gave; the error shows it instead of name, which the instance may not know.
func (r *WorkerResources) CheckDrive(name, ref string) error {
	key := WorkerResourceRef{WorkerResourceDrive, name}
	if r.Unlimited() || (r != nil && (r.owned[key] || (r.allowUnowned && !r.assigned[key]))) {
		return nil
	}
	return resourceRefused(WorkerResourceDrive, ref)
}

// resourceRefused does not say who may use the resource.
func resourceRefused(kind WorkerResourceKind, name string) error {
	return fmt.Errorf("%s %q is not allowed for this instance's workers: %w", kind, name, ErrPermissionDenied)
}

// ProjectIDPrefix starts every project ID.
const ProjectIDPrefix = "prj_"

// LooksLikeProjectID reports whether s has the form of a project ID. Policy
// rules and other settings read such a value as an ID, so no project may be
// given a name like this.
func LooksLikeProjectID(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(s), ProjectIDPrefix)
}

// InstanceIDPrefix starts every workflow instance ID, and no instance key.
const InstanceIDPrefix = "ins_"

// LooksLikeInstanceID reports whether s has the form of an instance ID.
func LooksLikeInstanceID(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(s), InstanceIDPrefix)
}

var projectIDPattern = regexp.MustCompile(`^prj_[A-Za-z0-9_-]+$`)

// WorkerResourceProjects is the deprecated setting --worker-resource-projects,
// which is imported once: the project IDs listed for each share and drive.
type WorkerResourceProjects map[WorkerResourceRef][]string

// ParseWorkerResourceProjects reads a comma-separated list of
// share:<name>=<project ID> and drive:<name>=<project ID> entries. It returns
// nil for a blank list.
func ParseWorkerResourceProjects(raw string) (WorkerResourceProjects, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	p := WorkerResourceProjects{}
	for entry := range strings.SplitSeq(raw, ",") {
		if err := p.add(strings.TrimSpace(entry)); err != nil {
			return nil, fmt.Errorf("entry %q: %w", strings.TrimSpace(entry), err)
		}
	}
	return p, nil
}

func (p WorkerResourceProjects) add(entry string) error {
	resource, project, ok := strings.Cut(entry, "=")
	if !ok {
		return errors.New("want share:<name>=<project ID> or drive:<name>=<project ID>")
	}
	ref, err := ParseWorkerResourceRef(resource)
	if err != nil {
		return err
	}
	if project = strings.TrimSpace(project); !projectIDPattern.MatchString(project) {
		return fmt.Errorf("%q is not a project ID (prj_...); names are not accepted because they can change", project)
	}
	p[ref] = append(p[ref], project)
	return nil
}

// Limits reports whether the setting has entries of a kind. If so, it refused
// every resource of that kind that is not listed.
func (p WorkerResourceProjects) Limits(kind WorkerResourceKind) bool {
	for ref := range p {
		if ref.Kind == kind {
			return true
		}
	}
	return false
}

// Lists reports whether ref is listed for the project, itself or as a folder of
// a listed parent share.
func (p WorkerResourceProjects) Lists(ref WorkerResourceRef, projectID string) bool {
	if slices.Contains(p[ref], projectID) {
		return true
	}
	parent, folder, ok := strings.Cut(ref.Name, "/")
	return ok && ref.Kind == WorkerResourceShare && ValidCredentialRef(folder) &&
		slices.Contains(p[WorkerResourceRef{WorkerResourceShare, parent + "/*"}], projectID)
}
