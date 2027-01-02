// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// MilestoneScopeType is what a milestone plans for: one project, one team, or
// the whole fort.
type MilestoneScopeType string

// MilestoneStatus is where a milestone is in its life.
type MilestoneStatus string

// Bucket is the backlog a work item outside a milestone waits in. Icebox items
// are parked: never auto-promoted and never started while iceboxed.
type Bucket string

// WorkItemHorizon selects work items by planning horizon.
type WorkItemHorizon string

const (
	MilestoneScopeProject MilestoneScopeType = "project"
	MilestoneScopeTeam    MilestoneScopeType = "team"
	MilestoneScopeOrg     MilestoneScopeType = "org"

	MilestoneStatusActive    MilestoneStatus = "active"
	MilestoneStatusPlanned   MilestoneStatus = "planned"
	MilestoneStatusCompleted MilestoneStatus = "completed"

	BucketBacklog Bucket = "backlog"
	BucketIcebox  Bucket = "icebox"

	// HorizonActive .. HorizonIcebox select one band of the default stack:
	// active milestones, the active cutline, planned milestones, unassigned
	// backlog, icebox. HorizonAll selects every band including the icebox.
	HorizonActive     WorkItemHorizon = "active"
	HorizonPlanned    WorkItemHorizon = "planned"
	HorizonUnassigned WorkItemHorizon = "unassigned"
	HorizonIcebox     WorkItemHorizon = "icebox"
	HorizonAll        WorkItemHorizon = "all"

	// DefaultOrgScopeID is the scope ID of every org milestone: the fort has
	// exactly one org.
	DefaultOrgScopeID = "default"

	// RankStep is the gap between neighbouring work item ranks, so an item
	// can be placed between two others without renumbering the group.
	RankStep int64 = 1024
)

// Milestone is an ordered planning horizon. Active and planned milestones of
// one scope each have a strict 1-based Position (#1, #2, ...); completed ones
// have Position 0.
type Milestone struct {
	ID          string             `json:"id"`
	Key         string             `json:"key"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	ScopeType   MilestoneScopeType `json:"scope_type"`
	ScopeID     string             `json:"scope_id"`
	Status      MilestoneStatus    `json:"status"`
	Position    int                `json:"position"`
	TargetDate  *time.Time         `json:"target_date,omitempty"`
	CompletedAt *time.Time         `json:"completed_at,omitempty"`
	CreatedAt   time.Time          `json:"created_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
}

// MilestoneLinks are the milestones directly linked below (children) and
// above (parents) a milestone.
type MilestoneLinks struct {
	Children []*Milestone `json:"children"`
	Parents  []*Milestone `json:"parents"`
}

// MilestoneFilter selects milestones; empty fields match everything.
type MilestoneFilter struct {
	ScopeType MilestoneScopeType
	ScopeID   string
	Status    MilestoneStatus
}

// MilestonePatch is a partial update to a milestone's descriptive fields.
// Status and position change only through activate, complete and reorder.
type MilestonePatch struct {
	Key         *string
	Name        *string
	Description *string
	// TargetDate sets the target date; ClearTargetDate removes it.
	TargetDate      *time.Time
	ClearTargetDate bool
}

// CompleteMilestoneRequest describes how a milestone is completed.
type CompleteMilestoneRequest struct {
	// CarryOverMilestoneID receives the milestone's open items. Empty picks
	// the next active milestone of the scope, else the first planned one,
	// else unassigns the items.
	CarryOverMilestoneID string
	// PromoteNext nil promotes the first planned milestone only when no
	// active milestone remains; true always promotes it (as the last active
	// one); false never promotes.
	PromoteNext *bool
}

// MilestoneCompletion is the outcome of completing a milestone.
type MilestoneCompletion struct {
	Milestone *Milestone `json:"milestone"`
	// CarryOverMilestoneID is empty when the open items were unassigned.
	CarryOverMilestoneID string `json:"carry_over_milestone_id,omitempty"`
	CarriedItems         int    `json:"carried_items"`
	PromotedMilestoneID  string `json:"promoted_milestone_id,omitempty"`
}

// WorkItemFilter selects work items of an instance for a stacked listing.
type WorkItemFilter struct {
	InstanceID  string
	StepID      string
	AgentID     string
	Priority    Priority
	MilestoneID string
	Bucket      Bucket
	// Tags keeps items that have all of these (normalized) tags.
	Tags []string
	// Horizon "" lists every band except the icebox, which IncludeIcebox
	// adds at the end.
	Horizon       WorkItemHorizon
	IncludeIcebox bool
}

// WorkItemPlacement moves a work item between milestones and buckets and
// within its group. Nil/empty fields are left unchanged.
type WorkItemPlacement struct {
	// MilestoneID assigns a milestone; a pointer to "" clears it.
	MilestoneID *string
	Bucket      *Bucket
	// Rank sets the rank as given; BeforeItemID/AfterItemID place the item
	// next to another item of its group. At most one of the three is set.
	Rank         *int64
	BeforeItemID string
	AfterItemID  string
	// DependsOn names the items a new item is blocked by. Only for
	// CreatePlacedWorkItem; an existing item takes WorkItemPatch.DependsOn.
	DependsOn []string
	// Once makes creating the item safe to repeat. Only for
	// CreatePlacedWorkItem.
	Once *CreateOnce
}

// Empty reports whether p moves nothing.
func (p *WorkItemPlacement) Empty() bool {
	return p == nil || (p.MilestoneID == nil && p.Bucket == nil && p.Rank == nil && p.BeforeItemID == "" && p.AfterItemID == "")
}

// Validate checks p on its own.
func (p *WorkItemPlacement) Validate() error {
	if p == nil {
		return nil
	}
	if p.Bucket != nil && !ValidBucket(*p.Bucket) {
		return fmt.Errorf("%w: bucket %q must be backlog or icebox", ErrValidation, *p.Bucket)
	}
	if p.MilestoneID != nil && *p.MilestoneID != "" && p.Bucket != nil && *p.Bucket == BucketIcebox {
		return fmt.Errorf("%w: an icebox item cannot be in a milestone: give either milestone_id or bucket=icebox", ErrValidation)
	}
	n := 0
	if p.Rank != nil {
		n++
	}
	if p.BeforeItemID != "" {
		n++
	}
	if p.AfterItemID != "" {
		n++
	}
	if n > 1 {
		return fmt.Errorf("%w: rank, before_item_id and after_item_id are mutually exclusive", ErrValidation)
	}
	return nil
}

// ApplyPlacement sets w's milestone and bucket from p, keeping the icebox
// invariant: assigning a milestone moves the item to the backlog, and
// iceboxing it leaves its milestone. It reports whether the item changed
// group (milestone or bucket).
func ApplyPlacement(w *WorkItem, p *WorkItemPlacement) (moved bool, err error) {
	if err := p.Validate(); err != nil {
		return false, err
	}
	if p == nil {
		return false, nil
	}
	oldMilestone, oldBucket := w.MilestoneID, w.Bucket
	if p.Bucket != nil {
		w.Bucket = *p.Bucket
		if w.Bucket == BucketIcebox {
			w.MilestoneID = ""
		}
	}
	if p.MilestoneID != nil {
		w.MilestoneID = *p.MilestoneID
		if w.MilestoneID != "" {
			w.Bucket = BucketBacklog
		}
	}
	if w.Bucket == "" {
		w.Bucket = BucketBacklog
	}
	return w.MilestoneID != oldMilestone || w.Bucket != oldBucket, nil
}

// ValidBucket reports whether b is a known bucket.
func ValidBucket(b Bucket) bool { return b == BucketBacklog || b == BucketIcebox }

// ValidHorizon reports whether h is a known horizon or empty.
func ValidHorizon(h WorkItemHorizon) bool {
	switch h {
	case "", HorizonActive, HorizonPlanned, HorizonUnassigned, HorizonIcebox, HorizonAll:
		return true
	}
	return false
}

var milestoneKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// NormalizeMilestoneScope validates scopeType and returns the scope ID to
// store: org scopes always use DefaultOrgScopeID.
func NormalizeMilestoneScope(scopeType MilestoneScopeType, scopeID string) (string, error) {
	scopeID = strings.TrimSpace(scopeID)
	switch scopeType {
	case MilestoneScopeOrg:
		if scopeID != "" && scopeID != DefaultOrgScopeID {
			return "", fmt.Errorf("%w: org milestones use scope_id %q", ErrValidation, DefaultOrgScopeID)
		}
		return DefaultOrgScopeID, nil
	case MilestoneScopeProject, MilestoneScopeTeam:
		if scopeID == "" {
			return "", fmt.Errorf("%w: %s milestones need a scope_id", ErrValidation, scopeType)
		}
		return scopeID, nil
	}
	return "", fmt.Errorf("%w: scope_type %q must be project, team or org", ErrValidation, scopeType)
}

// Validate checks a milestone about to be created.
func (m *Milestone) Validate() error {
	scopeID, err := NormalizeMilestoneScope(m.ScopeType, m.ScopeID)
	if err != nil {
		return err
	}
	m.ScopeID = scopeID
	if err := ValidateMilestoneKey(m.Key); err != nil {
		return err
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("%w: milestone name must not be empty", ErrValidation)
	}
	switch m.Status {
	case "":
		m.Status = MilestoneStatusPlanned
	case MilestoneStatusPlanned, MilestoneStatusActive:
	default:
		return fmt.Errorf("%w: a new milestone is planned or active, not %q", ErrValidation, m.Status)
	}
	return nil
}

// ValidateMilestoneKey checks a milestone key: lowercase letters, digits,
// '.', '_' and '-', starting with a letter or digit.
func ValidateMilestoneKey(key string) error {
	if !milestoneKeyRE.MatchString(key) {
		return fmt.Errorf("%w: milestone key %q must be 1-63 lowercase letters, digits, '.', '_' or '-'", ErrValidation, key)
	}
	return nil
}

// Validate checks p on its own.
func (p *MilestonePatch) Validate() error {
	if p.Key != nil {
		if err := ValidateMilestoneKey(*p.Key); err != nil {
			return err
		}
	}
	if p.Name != nil && strings.TrimSpace(*p.Name) == "" {
		return fmt.Errorf("%w: milestone name must not be empty", ErrValidation)
	}
	if p.TargetDate != nil && p.ClearTargetDate {
		return fmt.Errorf("%w: target_date and clear_target_date are mutually exclusive", ErrValidation)
	}
	return nil
}

// MilestoneAccepts reports whether an item of inst may be in m: project
// milestones take items of instances bound to that project, team milestones
// items of instances of that team, org milestones any item.
func MilestoneAccepts(m *Milestone, inst *WorkflowInstance) error {
	switch m.ScopeType {
	case MilestoneScopeOrg:
		return nil
	case MilestoneScopeProject:
		if inst.ProjectID == m.ScopeID {
			return nil
		}
		return fmt.Errorf("%w: milestone %s belongs to project %q, but instance %s is bound to project %q",
			ErrValidation, m.Key, m.ScopeID, inst.ID, inst.ProjectID)
	case MilestoneScopeTeam:
		if inst.TeamID == m.ScopeID {
			return nil
		}
		return fmt.Errorf("%w: milestone %s belongs to team %q, but instance %s belongs to team %q",
			ErrValidation, m.Key, m.ScopeID, inst.ID, inst.TeamID)
	}
	return fmt.Errorf("%w: milestone %s has unknown scope %q", ErrValidation, m.Key, m.ScopeType)
}

// MilestoneStore persists milestones and the planning order of work items.
// Every method that moves milestones keeps the positions of the active and of
// the planned milestones of each scope contiguous (1..N).
type MilestoneStore interface {
	// CreateMilestone appends m as the last milestone of its status in its
	// scope and sets its position and times. ErrAlreadyExists for a key the
	// scope already has.
	CreateMilestone(ctx context.Context, m *Milestone) error
	GetMilestone(ctx context.Context, id string) (*Milestone, error)
	// ListMilestones returns active, then planned, then completed milestones,
	// each by position (completed: newest first).
	ListMilestones(ctx context.Context, f MilestoneFilter) ([]*Milestone, error)
	UpdateMilestone(ctx context.Context, id string, p *MilestonePatch) (*Milestone, error)
	// DeleteMilestone removes the milestone, unassigns its items and
	// compacts the positions of its scope.
	DeleteMilestone(ctx context.Context, id string) error
	// ActivateMilestone makes a planned milestone active at position (1-based,
	// clamped to 1..active+1; 0 appends it last) without demoting other
	// active milestones. Activating an active milestone moves it to position.
	ActivateMilestone(ctx context.Context, id string, position int) (*Milestone, error)
	// CompleteMilestone completes an active or planned milestone in one
	// transaction: see CompleteMilestoneRequest.
	CompleteMilestone(ctx context.Context, id string, req CompleteMilestoneRequest) (*MilestoneCompletion, error)
	// ReorderMilestones sets the order of the milestones of one status in a
	// scope. ids must name exactly those milestones.
	ReorderMilestones(ctx context.Context, scopeType MilestoneScopeType, scopeID string, status MilestoneStatus, ids []string) ([]*Milestone, error)
	// ListMilestoneItems returns the items of a milestone, across instances,
	// by rank, created_at, id. includeLinked adds the items of every milestone
	// linked below it, transitively (each item once).
	ListMilestoneItems(ctx context.Context, id string, includeLinked bool) ([]*WorkItem, error)
	// LinkMilestone links child below parent. ErrNotFound if either is
	// missing, ErrValidation for a self-link or a link that would close a
	// cycle, ErrAlreadyExists if the link exists.
	LinkMilestone(ctx context.Context, parentID, childID string) error
	// UnlinkMilestone removes the link; ErrNotFound if there is none.
	UnlinkMilestone(ctx context.Context, parentID, childID string) error
	// ListLinkedMilestones returns the milestones directly linked below
	// (children) and above (parents) id, each in ListMilestones order.
	// ErrNotFound if id is missing.
	ListLinkedMilestones(ctx context.Context, id string) (children, parents []*Milestone, err error)
	// ListWorkItemsStacked lists an instance's items in the default stack
	// order: active milestones by position, planned milestones by position,
	// unassigned backlog, icebox; within each, by rank, created_at, id.
	ListWorkItemsStacked(ctx context.Context, f WorkItemFilter) ([]*WorkItem, error)
	// PlaceWorkItem applies p to the item atomically and returns the result.
	// Moving to another group without a rank or neighbour appends the item at
	// the end of the group.
	PlaceWorkItem(ctx context.Context, id string, p *WorkItemPlacement) (*WorkItem, error)
	// CreatePlacedWorkItem creates w like CreateWorkItem and places it
	// next to p.BeforeItemID or p.AfterItemID of its group in the same
	// transaction, so a placement error creates nothing. w gives the
	// milestone and bucket; p.MilestoneID and p.Bucket must be nil. The
	// items in p.DependsOn are linked in that transaction too, so nobody
	// sees the item without its blockers.
	//
	// With p.Once it creates nothing when the key was used before:
	// *AlreadyCreatedError names the item if the request is the same, and
	// ErrIdempotencyConflict means it is not. A failed create keeps no key.
	CreatePlacedWorkItem(ctx context.Context, w *WorkItem, p *WorkItemPlacement) error
	// WorkItemCreatedOnce returns the ID of the item that once created in the
	// instance: ErrNotFound if the key is unused, ErrIdempotencyConflict if it
	// was used for another request.
	WorkItemCreatedOnce(ctx context.Context, instanceID string, once *CreateOnce) (string, error)
}
