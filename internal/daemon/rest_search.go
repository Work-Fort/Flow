// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// Limits of GET /v1/items.
const (
	searchDefaultLimit = 15
	searchMaxLimit     = 200
)

// Action kinds of a search entry (workItemSearchEntry.ActionKind).
const (
	actionKindAssigned = "assigned"
	actionKindApproval = "approval"
	actionKindBoth     = "both"
)

// includeSubject is the include value that adds WorkItemRow.subject.
const includeSubject = "subject"

// SearchWorkItemsInput is the query of GET /v1/items.
type SearchWorkItemsInput struct {
	Q             string   `query:"q" doc:"Matches a work item ID (exact or prefix, with or without wi_), a title substring or a description substring, case-insensitively, ranked in that order. Empty returns all items in sort order."`
	Limit         int      `query:"limit" default:"15" minimum:"1" maximum:"200" doc:"Maximum number of items"`
	Offset        int      `query:"offset" default:"0" minimum:"0" doc:"Number of matching items to skip"`
	ProjectID     string   `query:"project_id" doc:"Only items of these projects (comma-separated IDs or keys)"`
	InstanceID    string   `query:"instance_id" doc:"Only items of these instances (comma-separated IDs or keys)"`
	TemplateID    string   `query:"template_id" doc:"Only items of instances of these templates (comma-separated IDs or keys)"`
	Assignee      string   `query:"assignee" doc:"Only items assigned to one of these (comma-separated): me (the caller), unassigned, or a principal or username"`
	NeedsMyAction bool     `query:"needs_my_action" doc:"Only open items waiting for the caller: assigned to them, or at a gate that explicitly targets them (approver role they hold, or assigned to them) which they may still approve. An item assigned to them at the blocked step of a human-action only matches when it is due within a day or overdue"`
	ActionKind    string   `query:"action_kind" doc:"Narrows needs_my_action (implied) to items assigned to the caller or waiting for their approval"`
	DueWithin     string   `query:"due_within" doc:"Narrows needs_my_action (required) to items due within this time from now, such as 24h or 86400s. Overdue items and items without a readable due_at always match."`
	Priority      string   `query:"priority" doc:"Only items of these priorities (comma-separated: critical, high, normal, low)"`
	Tag           []string `query:"tag,explode" doc:"Only items with this tag; several (repeated or comma-separated) mean all of them"`
	State         string   `query:"state" doc:"open: the current step has outgoing transitions; closed: it has none. Default open with needs_my_action, else all."`
	StepType      string   `query:"step_type" doc:"Only items at a step of this type"`
	StepID        string   `query:"step_id" doc:"Only items at these steps (comma-separated IDs or keys)"`
	Sort          string   `query:"sort" doc:"Order of the items (after the q ranking): updated_desc (default), priority_desc, created_desc or due_asc (fields.due_at, items without one last)"`
	PRRepo        string   `query:"pr_repo" doc:"Only items whose pr link is in one of these repositories (comma-separated, case-insensitive): its forge repo (owner/name) or its Combine repo"`
	PRNumber      string   `query:"pr_number" doc:"Only items whose pr link has one of these pull request numbers (comma-separated)"`
	HasPR         bool     `query:"has_pr" doc:"Only items with a pr link: a GitHub pull request, or a Combine branch before it is published"`
	SubjectKind   string   `query:"subject_kind" doc:"Only items at a gate whose saved approval subject for this visit has exactly this kind"`
	SubjectAction []string `query:"subject_action,explode" doc:"<key>:<value>, split at the first colon: only items at a gate whose saved approval subject for this visit has exactly this action input. Repeat it (at most 8) to require several. A key has 1 to 63 bytes, a value at most 256."`
	Include       []string `query:"include,explode" doc:"Optional parts to add to each item (repeated). Known: subject. Others are ignored."`
}

// Resolve reads subject_action as sent: Huma drops an empty value, which would
// return every item instead of refusing the malformed entry.
func (in *SearchWorkItemsInput) Resolve(ctx huma.Context) []error {
	u := ctx.URL()
	in.SubjectAction = u.Query()["subject_action"]
	return nil
}

// workItemSearchEntry documents one row, workfort.flow.v1.WorkItemRow, in the
// OpenAPI document (a test checks its fields against the Proto message). The
// answer itself is written from the Proto type.
type workItemSearchEntry struct {
	ID              string          `json:"id"`
	Title           string          `json:"title"`
	InstanceID      string          `json:"instance_id"`
	InstanceName    string          `json:"instance_name"`
	ProjectID       string          `json:"project_id,omitempty"`
	ProjectName     string          `json:"project_name,omitempty"`
	TemplateID      string          `json:"template_id,omitempty"`
	TemplateKey     string          `json:"template_key,omitempty"`
	CurrentStepID   string          `json:"current_step_id"`
	Status          string          `json:"status,omitempty" doc:"Name of the current step"`
	Tone            string          `json:"tone,omitempty" enum:"neutral,info,success,warning,danger"`
	StepType        string          `json:"step_type,omitempty" enum:"task,gate"`
	IsTerminal      bool            `json:"is_terminal" doc:"The current step has no outgoing transitions"`
	AssignedAgentID string          `json:"assigned_agent_id,omitempty"`
	ActionKind      string          `json:"action_kind,omitempty" enum:"assigned,approval,both" doc:"What the item waits for from the caller, if anything"`
	Priority        string          `json:"priority"`
	Requester       string          `json:"requester,omitempty" doc:"fields.requester"`
	DueAt           string          `json:"due_at,omitempty" doc:"fields.due_at"`
	ActionURLsCount int             `json:"action_urls_count,omitempty" doc:"Number of fields.action_urls"`
	URL             string          `json:"url"`
	CreatedAt       *time.Time      `json:"created_at,omitempty"`
	UpdatedAt       time.Time       `json:"updated_at"`
	PR              *workItemPRLink `json:"pr,omitempty" doc:"Pull request the item is linked to; absent when it has neither a pull request nor a Combine branch"`
	Tags            []string        `json:"tags,omitempty" nullable:"false" doc:"The item's tags, sorted; left out when it has none"`
	Subject         *searchSubject  `json:"subject,omitempty" doc:"What an approval at the item's current gate is for, as in GET /v1/items/{id}/gate; only with include=subject, and absent when there is none"`
}

// searchSubject documents workfort.flow.v1.ApprovalSubject.
type searchSubject struct {
	Kind    string                     `json:"kind"`
	Ref     string                     `json:"ref"`
	Digest  string                     `json:"digest"`
	Details []domain.GateSubjectDetail `json:"details,omitempty" nullable:"false"`
}

// searchWorkItemsBody documents the answer, workfort.flow.v1.SearchWorkItemsResponse,
// in the OpenAPI document.
type searchWorkItemsBody struct {
	Items []workItemSearchEntry `json:"items,omitempty" nullable:"false" doc:"The matching items after limit and offset; left out when there are none"`
	Total int32                 `json:"total" doc:"Number of matching items before limit and offset"`
}

// searchWorkItemsOutput is a flowv1.SearchWorkItemsResponse as ProtoJSON.
type searchWorkItemsOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// actionSummaryOutput is a flowv1.ActionSummary as ProtoJSON.
type actionSummaryOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// actionSummaryBody documents flowv1.ActionSummary in the OpenAPI schema.
type actionSummaryBody struct {
	AssignedCount int  `json:"assigned_count" doc:"Open items assigned to the caller"`
	ApprovalCount int  `json:"approval_count" doc:"Open items waiting for the caller's approval"`
	TotalCount    int  `json:"total_count" doc:"Open items needing the caller's action (each counted once)"`
	DueSoonCount  *int `json:"due_soon_count,omitempty" doc:"The items of total_count that have no due_at or are due within the caller's badge_due_within; only while they set one"`
	CeremonyCount *int `json:"ceremony_count,omitempty" doc:"Pending hardware-key ceremonies that wait for the caller. Not part of the other counts"`
}

func registerWorkItemSearchRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "search-work-items",
		Method:      http.MethodGet,
		Path:        "/v1/items",
		Summary:     "Search work items across the projects the caller may read",
		Description: "Items of instances whose project the caller may not read are never returned. " +
			"An unknown or unreadable project_id, instance_id or template_id returns no items.",
		Tags: []string{"WorkItems"},
		Responses: map[string]*huma.Response{"200": {
			Description: "workfort.flow.v1.SearchWorkItemsResponse as ProtoJSON; empty fields are left out, except total and is_terminal",
			Content: map[string]*huma.MediaType{"application/json": {
				// Inline: Huma adds a $schema field, which is not sent, to a schema it refers to.
				Schema: api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[searchWorkItemsBody](), false, "SearchWorkItemsResponse"),
			}},
		}},
	}, func(ctx context.Context, input *SearchWorkItemsInput) (*searchWorkItemsOutput, error) {
		if err := requireIdentity(ctx, authz); err != nil {
			return nil, err
		}
		res, err := newItemSearcher(store, svc, authz).search(ctx, searchParamsOf(input))
		if err != nil {
			return nil, mapSearchErr(err)
		}
		body, err := wire.Marshal(res)
		if err != nil {
			return nil, err
		}
		return &searchWorkItemsOutput{ContentType: "application/json", Body: body}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-my-action-summary",
		Method:      http.MethodGet,
		Path:        "/v1/me/action-summary",
		Summary:     "Count the open work items needing the caller's action",
		Description: "Uses the same predicate as GET /v1/items?needs_my_action=true. The action badge is due_soon_count when it is set, else total_count.",
		Tags:        []string{"WorkItems"},
		Responses: map[string]*huma.Response{"200": {
			Description: "workfort.flow.v1.ActionSummary as ProtoJSON",
			Content: map[string]*huma.MediaType{"application/json": {
				Schema: api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[actionSummaryBody](), false, "ActionSummary"),
			}},
		}},
	}, func(ctx context.Context, _ *struct{}) (*actionSummaryOutput, error) {
		if err := requireIdentity(ctx, authz); err != nil {
			return nil, err
		}
		sum, _, err := newItemSearcher(store, svc, authz).actionSummary(ctx)
		if err != nil {
			return nil, mapSearchErr(err)
		}
		waiting := 0
		if person, err := signedInPerson(ctx); err == nil {
			if waiting, err = store.CountCeremoniesFor(ctx, person.Issuer, person.Subject, time.Now()); err != nil {
				return nil, mapDomainErr(err)
			}
		}
		sum.CeremonyCount = proto.Int32(int32(waiting))
		body, err := wire.Marshal(sum)
		if err != nil {
			return nil, err
		}
		return &actionSummaryOutput{ContentType: "application/json", Body: body}, nil
	})
}

// errSubjectAction is a malformed subject_action, answered with 400 as Proto's
// SearchWorkItemsRequest says.
var errSubjectAction = fmt.Errorf("%w: invalid subject_action", domain.ErrValidation)

func mapSearchErr(err error) error {
	if errors.Is(err, errSubjectAction) {
		return huma.Error400BadRequest(err.Error())
	}
	if errors.Is(err, domain.ErrValidation) {
		return huma.Error422UnprocessableEntity(err.Error())
	}
	return mapDomainErr(err)
}

// itemSearchParams are the filters of a work item search (REST, MCP, CLI).
type itemSearchParams struct {
	Q, ProjectID, InstanceID, TemplateID, Assignee string
	ActionKind, Priority, State, StepType, StepID  string
	Sort, DueWithin                                string
	PRRepo, PRNumber                               string
	Tags                                           []string
	SubjectKind                                    string
	SubjectAction, Include                         []string
	NeedsMyAction, HasPR                           bool
	Limit, Offset                                  int
}

func searchParamsOf(in *SearchWorkItemsInput) itemSearchParams {
	return itemSearchParams{
		Q: in.Q, ProjectID: in.ProjectID, InstanceID: in.InstanceID, TemplateID: in.TemplateID,
		Assignee: in.Assignee, ActionKind: in.ActionKind, Priority: in.Priority, State: in.State,
		StepType: in.StepType, StepID: in.StepID, Sort: in.Sort, NeedsMyAction: in.NeedsMyAction,
		PRRepo: in.PRRepo, PRNumber: in.PRNumber, HasPR: in.HasPR, Tags: in.Tag,
		SubjectKind: in.SubjectKind, SubjectAction: in.SubjectAction, Include: in.Include,
		DueWithin: in.DueWithin,
		Limit:     in.Limit, Offset: in.Offset,
	}
}

// itemSearcher runs one search request.
type itemSearcher struct {
	store  domain.Store
	svc    *workflow.Service
	r      *refResolver
	caller workflow.ActionCaller
	check  *workflow.ActionChecker
	// blockedUntil is when the first blocked item that match left out needs
	// its assignee again (zero when there is none).
	blockedUntil time.Time
}

func newItemSearcher(store domain.Store, svc *workflow.Service, authz *AuthzService) *itemSearcher {
	return &itemSearcher{store: store, svc: svc, r: newRefResolver(store, authz)}
}

// splitList splits a comma-separated list, dropping blanks.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func validateSearch(p *itemSearchParams) error {
	bad := func(name, v string) error {
		return fmt.Errorf("%w: invalid %s %q", domain.ErrValidation, name, v)
	}
	switch p.Sort {
	case "", domain.SortUpdatedDesc, domain.SortPriorityDesc, domain.SortCreatedDesc, domain.SortDueAsc:
	default:
		return bad("sort", p.Sort)
	}
	switch p.State {
	case "", "open", "closed", "all":
	default:
		return bad("state", p.State)
	}
	switch p.StepType {
	case "", string(domain.StepTypeTask), string(domain.StepTypeGate):
	default:
		return bad("step_type", p.StepType)
	}
	switch p.ActionKind {
	case "", actionKindAssigned, actionKindApproval:
	default:
		return bad("action_kind", p.ActionKind)
	}
	for _, pr := range splitList(p.Priority) {
		switch domain.Priority(pr) {
		case domain.PriorityCritical, domain.PriorityHigh, domain.PriorityNormal, domain.PriorityLow:
		default:
			return bad("priority", pr)
		}
	}
	var err error
	if p.Tags, err = tagFilter(p.Tags); err != nil {
		return err
	}
	if p.Limit <= 0 {
		p.Limit = searchDefaultLimit
	}
	if p.Limit > searchMaxLimit {
		return fmt.Errorf("%w: limit must be at most %d", domain.ErrValidation, searchMaxLimit)
	}
	if p.Offset < 0 {
		return fmt.Errorf("%w: offset must not be negative", domain.ErrValidation)
	}
	if p.ActionKind != "" {
		p.NeedsMyAction = true
	}
	if p.State == "" {
		p.State = "all"
		if p.NeedsMyAction {
			p.State = "open"
		}
	}
	return nil
}

// parseDueWithin reads due_within of a validated p; nil is no limit.
func parseDueWithin(p itemSearchParams) (*time.Duration, error) {
	if p.DueWithin == "" {
		return nil, nil
	}
	if !p.NeedsMyAction {
		return nil, fmt.Errorf("%w: due_within needs needs_my_action", domain.ErrValidation)
	}
	d, err := time.ParseDuration(p.DueWithin)
	if err != nil || d < 0 {
		return nil, fmt.Errorf("%w: invalid due_within %q", domain.ErrValidation, p.DueWithin)
	}
	return &d, nil
}

// maxSubjectActions bounds subject_action.
const maxSubjectActions = 8

// parseSubjectAction splits the "<key>:<value>" entries of subject_action.
func parseSubjectAction(entries []string) ([]domain.SubjectActionInput, error) {
	if len(entries) > maxSubjectActions {
		return nil, fmt.Errorf("%w: at most %d are allowed", errSubjectAction, maxSubjectActions)
	}
	var out []domain.SubjectActionInput
	for _, e := range entries {
		key, value, ok := strings.Cut(e, ":")
		switch {
		case !ok || key == "":
			return nil, fmt.Errorf("%w: it must be <key>:<value>", errSubjectAction)
		case len(key) > domain.MaxSubjectActionKey:
			return nil, fmt.Errorf("%w: a key has at most %d bytes", errSubjectAction, domain.MaxSubjectActionKey)
		case len(value) > domain.MaxSubjectActionValue:
			return nil, fmt.Errorf("%w: a value has at most %d bytes", errSubjectAction, domain.MaxSubjectActionValue)
		}
		out = append(out, domain.SubjectActionInput{Key: key, Value: value})
	}
	return out, nil
}

func hasNUL(ss ...string) bool {
	for _, s := range ss {
		if strings.ContainsRune(s, 0) {
			return true
		}
	}
	return false
}

// setCaller records the authenticated caller.
func (x *itemSearcher) setCaller(ctx context.Context) {
	x.caller = actionCallerOf(ctx, x.svc)
	x.check = x.svc.NewActionChecker(x.caller)
}

// actionCallerOf returns the authenticated caller of ctx, with the directory
// aliases of their names.
func actionCallerOf(ctx context.Context, svc *workflow.Service) workflow.ActionCaller {
	id, _ := flowauth.IdentityFromContext(ctx)
	var ids []string
	for _, v := range callerIDs(ctx) {
		if v != "" && !slices.Contains(ids, v) {
			ids = append(ids, v)
		}
	}
	// An item assigned by username may be stored under the caller's
	// directory principal; match it as the caller's too. ids[0] stays first.
	ids = svc.CallerAliases(ctx, ids)
	return workflow.ActionCaller{IDs: ids, AuthMethod: id.AuthMethod, Groups: id.Groups, Approver: approverOf(ctx, svc)}
}

// scope is the instances and templates a search covers.
type searchScope struct {
	instances []*domain.WorkflowInstance
	ids       []string
	writable  map[string]bool // instance ID -> caller holds work_item:transition
}

func (x *itemSearcher) resolveScope(ctx context.Context, p itemSearchParams, needWrite bool) (*searchScope, error) {
	resolve := func(list string, of func(context.Context, string) string) map[string]bool {
		refs := splitList(list)
		if len(refs) == 0 {
			return nil
		}
		set := map[string]bool{}
		for _, ref := range refs {
			set[of(ctx, ref)] = true
		}
		return set
	}
	projects := resolve(p.ProjectID, func(ctx context.Context, ref string) string { return projectIDOf(ctx, x.store, ref) })
	instances := resolve(p.InstanceID, func(ctx context.Context, ref string) string { return instanceIDOf(ctx, x.store, ref) })
	templates := resolve(p.TemplateID, func(ctx context.Context, ref string) string { return templateIDOf(ctx, x.store, ref) })

	all, err := x.store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	sc := &searchScope{writable: map[string]bool{}}
	for _, inst := range all {
		if (instances != nil && !instances[inst.ID]) || (projects != nil && !projects[inst.ProjectID]) ||
			(templates != nil && !templates[inst.TemplateID]) {
			continue
		}
		project, err := x.r.project(ctx, inst.ProjectID)
		if err != nil {
			return nil, err
		}
		target := project.In(inst)
		err = x.r.authorize(ctx, "work_item:read", target)
		if errors.Is(err, domain.ErrPermissionDenied) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if needWrite {
			err = x.r.authorize(ctx, policy.CapWorkItemTransition, target)
			if err != nil && !errors.Is(err, domain.ErrPermissionDenied) {
				return nil, err
			}
			sc.writable[inst.ID] = err == nil
		}
		x.r.instances[inst.ID] = inst
		sc.instances = append(sc.instances, inst)
		sc.ids = append(sc.ids, inst.ID)
	}
	return sc, nil
}

// templates returns the templates of the scope's instances, by ID, skipping
// missing ones.
func (x *itemSearcher) templates(ctx context.Context, sc *searchScope) (map[string]*refTemplate, error) {
	out := map[string]*refTemplate{}
	for _, inst := range sc.instances {
		if _, ok := out[inst.TemplateID]; ok {
			continue
		}
		tpl, err := x.r.template(ctx, inst.TemplateID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[inst.TemplateID] = tpl
	}
	return out, nil
}

// stepFilter returns the step IDs the state, step_type, step_id and subject
// filters allow (the latter only gates with an approval subject), and whether any of them is set.
func stepFilter(p itemSearchParams, tpls map[string]*refTemplate) ([]string, bool) {
	stepRefs := splitList(p.StepID)
	bySubject := p.SubjectKind != "" || len(p.SubjectAction) > 0
	if !bySubject && p.State == "all" && p.StepType == "" && len(stepRefs) == 0 {
		return nil, false
	}
	ids := []string{}
	for _, tpl := range tpls {
		for _, step := range tpl.ordered {
			terminal := !tpl.hasOutgoing[step.ID]
			switch {
			case p.State == "open" && terminal, p.State == "closed" && !terminal:
				continue
			case p.StepType != "" && string(step.Type) != p.StepType:
				continue
			case bySubject && !workflow.HasSubject(&step):
				continue
			case len(stepRefs) > 0 && !slices.Contains(stepRefs, step.ID) && !slices.Contains(stepRefs, step.Key):
				continue
			}
			if !slices.Contains(ids, step.ID) {
				ids = append(ids, step.ID)
			}
		}
	}
	return ids, true
}

// assigneeFilter sets the assignee filter of f from the assignee list.
func (x *itemSearcher) assigneeFilter(ctx context.Context, list string, f *domain.WorkItemSearchFilter) bool {
	refs := splitList(list)
	if len(refs) == 0 {
		return true
	}
	add := func(v string) {
		if v != "" && !slices.Contains(f.AssigneeIDs, v) {
			f.AssigneeIDs = append(f.AssigneeIDs, v)
		}
	}
	for _, ref := range refs {
		switch strings.ToLower(ref) {
		case "me":
			for _, id := range x.caller.IDs {
				add(id)
			}
		case "unassigned":
			f.Unassigned = true
		default:
			for _, v := range x.svc.AssigneeAliases(ctx, ref) {
				add(v)
			}
		}
	}
	return len(f.AssigneeIDs) > 0 || f.Unassigned
}

// search runs p for the caller.
func (x *itemSearcher) search(ctx context.Context, p itemSearchParams) (*flowv1.SearchWorkItemsResponse, error) {
	res := &flowv1.SearchWorkItemsResponse{Total: proto.Int32(0)}
	if err := validateSearch(&p); err != nil {
		return nil, err
	}
	dueWithin, err := parseDueWithin(p)
	if err != nil {
		return nil, err
	}
	subjectAction, err := parseSubjectAction(p.SubjectAction)
	if err != nil {
		return nil, err
	}
	prf, err := prFilterOf(p)
	if err != nil {
		return nil, err
	}
	// No stored ID or title contains NUL, and Postgres rejects it in a query.
	if hasNUL(p.Q, p.ProjectID, p.InstanceID, p.TemplateID, p.Assignee, p.StepID, p.PRRepo) {
		return res, nil
	}
	// Nor does a saved subject contain text that isn't valid.
	if !utf8.ValidString(p.SubjectKind) || hasNUL(p.SubjectKind) {
		return res, nil
	}
	for _, in := range subjectAction {
		if !domain.SearchableAction(in.Key, in.Value) {
			return res, nil
		}
	}
	x.setCaller(ctx)
	sc, err := x.resolveScope(ctx, p, true)
	if err != nil {
		return nil, err
	}
	if len(sc.ids) == 0 {
		return res, nil
	}
	tpls, err := x.templates(ctx, sc)
	if err != nil {
		return nil, err
	}
	f := domain.WorkItemSearchFilter{
		InstanceIDs: sc.ids, Query: strings.TrimSpace(p.Q), Limit: p.Limit, Offset: p.Offset,
		Priorities: splitList(p.Priority), Tags: p.Tags, Sort: p.Sort,
		SubjectKind: p.SubjectKind, SubjectAction: subjectAction,
	}
	f.StepIDs, f.FilterSteps = stepFilter(p, tpls)
	if !x.assigneeFilter(ctx, p.Assignee, &f) {
		return res, nil
	}

	if !p.NeedsMyAction && prf != nil {
		// The pr link depends on the instance's integrations, so the PR
		// filters run here, over every other match.
		f.Unlimited = true
		items, err := x.store.SearchWorkItems(ctx, f)
		if err != nil {
			return nil, err
		}
		var kept []*domain.WorkItem
		for _, wi := range items {
			ok, err := x.r.keepPR(ctx, prf, wi)
			if err != nil {
				return nil, err
			}
			if ok {
				kept = append(kept, wi)
			}
		}
		res.Total = proto.Int32(int32(len(kept)))
		for i := p.Offset; i < len(kept) && i < p.Offset+p.Limit; i++ {
			kind, err := x.actionKind(ctx, sc, kept[i])
			if err != nil {
				return nil, err
			}
			entry, err := x.entry(ctx, p, kept[i])
			if err != nil {
				return nil, err
			}
			entry.ActionKind = kind
			res.Items = append(res.Items, entry)
		}
		return res, nil
	}

	if !p.NeedsMyAction {
		total, err := x.store.CountWorkItems(ctx, f)
		if err != nil {
			return nil, err
		}
		items, err := x.store.SearchWorkItems(ctx, f)
		if err != nil {
			return nil, err
		}
		res.Total = proto.Int32(int32(total))
		for _, wi := range items {
			kind, err := x.actionKind(ctx, sc, wi)
			if err != nil {
				return nil, err
			}
			entry, err := x.entry(ctx, p, wi)
			if err != nil {
				return nil, err
			}
			entry.ActionKind = kind
			res.Items = append(res.Items, entry)
		}
		return res, nil
	}

	matches, err := x.actionItems(ctx, sc, tpls, f)
	if err != nil {
		return nil, err
	}
	// The store orders due_at as text; here it is read as a time, as the due
	// window does. With q, the best match stays first.
	if p.Sort == domain.SortDueAsc && f.Query == "" {
		slices.SortStableFunc(matches, compareDue)
	}
	var kept []actionMatch
	now := time.Now()
	for _, m := range matches {
		if dueWithin != nil {
			if enters, ok := domain.EntersDueWindow(m.item.Fields, *dueWithin); ok && enters.After(now) {
				continue
			}
		}
		switch {
		case p.ActionKind == actionKindAssigned && !m.assigned:
		case p.ActionKind == actionKindApproval && !m.approval:
		default:
			if prf != nil {
				ok, err := x.r.keepPR(ctx, prf, m.item)
				if err != nil {
					return nil, err
				}
				if !ok {
					continue
				}
			}
			kept = append(kept, m)
		}
	}
	res.Total = proto.Int32(int32(len(kept)))
	for i := p.Offset; i < len(kept) && i < p.Offset+p.Limit; i++ {
		entry, err := x.entry(ctx, p, kept[i].item)
		if err != nil {
			return nil, err
		}
		entry.ActionKind = kept[i].kind()
		res.Items = append(res.Items, entry)
	}
	return res, nil
}

// entry is the row of wi with the optional parts p includes.
func (x *itemSearcher) entry(ctx context.Context, p itemSearchParams, wi *domain.WorkItem) (*flowv1.WorkItemRow, error) {
	row, err := x.r.searchEntry(ctx, wi)
	if err != nil || !slices.Contains(p.Include, includeSubject) {
		return row, err
	}
	tpl, err := x.r.template(ctx, row.GetTemplateId())
	if errors.Is(err, domain.ErrNotFound) {
		return row, nil
	}
	if err != nil {
		return nil, err
	}
	step, ok := tpl.steps[wi.CurrentStepID]
	if !ok {
		return row, nil
	}
	g, err := x.svc.ShownSubject(ctx, &step, wi)
	if err != nil {
		return nil, err
	}
	row.Subject = gateSubjectToProto(g)
	return row, nil
}

type actionMatch struct {
	item               *domain.WorkItem
	assigned, approval bool
}

// compareDue orders by due time, items without a readable one last.
func compareDue(a, b actionMatch) int {
	da, oka := domain.ItemDueAt(a.item.Fields)
	db, okb := domain.ItemDueAt(b.item.Fields)
	switch {
	case oka && okb:
		return da.Compare(db)
	case oka:
		return -1
	case okb:
		return 1
	}
	return 0
}

func (m actionMatch) kind() string {
	switch {
	case m.assigned && m.approval:
		return actionKindBoth
	case m.assigned:
		return actionKindAssigned
	case m.approval:
		return actionKindApproval
	}
	return ""
}

// actionItems returns, in f's order, every item of f that needs the caller's
// action (the needs_my_action predicate).
func (x *itemSearcher) actionItems(ctx context.Context, sc *searchScope, tpls map[string]*refTemplate, f domain.WorkItemSearchFilter) ([]actionMatch, error) {
	f.FilterAction = true
	f.ActionAssigneeIDs = x.caller.IDs
	// Gates whose approver role the caller holds, in templates of instances
	// where the caller may decide. Gates assigned to the caller come with
	// the assignee condition.
	writableTemplates := map[string]bool{}
	for _, inst := range sc.instances {
		if sc.writable[inst.ID] {
			writableTemplates[inst.TemplateID] = true
		}
	}
	for id, tpl := range tpls {
		if !writableTemplates[id] {
			continue
		}
		for _, step := range tpl.ordered {
			if step.Type == domain.StepTypeGate && step.Approval != nil && step.Approval.ApproverRoleID != "" &&
				x.check.HoldsRole(ctx, step.Approval.ApproverRoleID) {
				f.ActionStepIDs = append(f.ActionStepIDs, step.ID)
			}
		}
	}
	f.Unlimited = true
	items, err := x.store.SearchWorkItems(ctx, f)
	if err != nil {
		return nil, err
	}
	var out []actionMatch
	for _, wi := range items {
		m, err := x.match(ctx, sc, wi)
		if err != nil {
			return nil, err
		}
		if m.assigned || m.approval {
			out = append(out, m)
		}
	}
	return out, nil
}

// match decides what wi waits for from the caller.
func (x *itemSearcher) match(ctx context.Context, sc *searchScope, wi *domain.WorkItem) (actionMatch, error) {
	m := actionMatch{item: wi}
	inst, err := x.r.instance(ctx, wi.InstanceID)
	if err != nil {
		return m, err
	}
	tpl, err := x.r.template(ctx, inst.TemplateID)
	if errors.Is(err, domain.ErrNotFound) {
		m.assigned = x.check.IsAssigned(wi)
		return m, nil
	}
	if err != nil {
		return m, err
	}
	// Items at a terminal step wait for nothing.
	if !tpl.hasOutgoing[wi.CurrentStepID] {
		return m, nil
	}
	m.assigned = x.check.IsAssigned(wi) && !x.waitsBlocked(wi)
	if !sc.writable[inst.ID] {
		return m, nil
	}
	if step, ok := tpl.steps[wi.CurrentStepID]; !ok || step.Type != domain.StepTypeGate {
		return m, nil
	}
	m.approval, err = x.check.AwaitsApproval(ctx, tpl.full, wi)
	return m, err
}

// waitsBlocked reports whether wi is blocked and not nearly due, so that its
// assignee has nothing to do yet.
func (x *itemSearcher) waitsBlocked(wi *domain.WorkItem) bool {
	if !domain.IsBlockedStep(wi.CurrentStepID) {
		return false
	}
	until, ok := domain.BlockedUntil(wi.Fields)
	if ok && !until.After(time.Now()) {
		return false
	}
	if ok && (x.blockedUntil.IsZero() || until.Before(x.blockedUntil)) {
		x.blockedUntil = until
	}
	return true
}

// actionKind is what wi waits for from the caller ("" for nothing). Items at
// a terminal step wait for nothing.
func (x *itemSearcher) actionKind(ctx context.Context, sc *searchScope, wi *domain.WorkItem) (string, error) {
	m, err := x.match(ctx, sc, wi)
	if err != nil {
		return "", err
	}
	return m.kind(), nil
}

// actionSummary counts the caller's open items needing action. next is when the
// counts change by themselves (zero when they don't): the first blocked item
// is nearly due or, while the caller has a due window, the first item not yet
// due soon enters it.
func (x *itemSearcher) actionSummary(ctx context.Context) (sum *flowv1.ActionSummary, next time.Time, err error) {
	prefs, err := callerPreferences(ctx, x.store)
	if err != nil {
		return nil, next, err
	}
	matches, err := x.actionMatches(ctx)
	if err != nil {
		return nil, next, err
	}
	var assigned, approval, dueSoon int32
	now := time.Now()
	next = x.blockedUntil
	for _, m := range matches {
		if m.assigned {
			assigned++
		}
		if m.approval {
			approval++
		}
		if prefs.BadgeDueWithin == nil {
			continue
		}
		enters, ok := domain.EntersDueWindow(m.item.Fields, *prefs.BadgeDueWithin)
		switch {
		case !ok || !enters.After(now):
			dueSoon++
		case next.IsZero() || enters.Before(next):
			next = enters
		}
	}
	sum = &flowv1.ActionSummary{
		AssignedCount: proto.Int32(assigned),
		ApprovalCount: proto.Int32(approval),
		TotalCount:    proto.Int32(int32(len(matches))),
	}
	if prefs.BadgeDueWithin != nil {
		sum.DueSoonCount = proto.Int32(dueSoon)
	}
	return sum, next, nil
}

// actionMatches returns the caller's open items needing action.
func (x *itemSearcher) actionMatches(ctx context.Context) ([]actionMatch, error) {
	p := itemSearchParams{NeedsMyAction: true}
	if err := validateSearch(&p); err != nil {
		return nil, err
	}
	x.setCaller(ctx)
	sc, err := x.resolveScope(ctx, p, true)
	if err != nil || len(sc.ids) == 0 {
		return nil, err
	}
	tpls, err := x.templates(ctx, sc)
	if err != nil {
		return nil, err
	}
	f := domain.WorkItemSearchFilter{InstanceIDs: sc.ids}
	f.StepIDs, f.FilterSteps = stepFilter(p, tpls)
	return x.actionItems(ctx, sc, tpls, f)
}

func (r *refResolver) searchEntry(ctx context.Context, wi *domain.WorkItem) (*flowv1.WorkItemRow, error) {
	inst, err := r.instance(ctx, wi.InstanceID)
	if err != nil {
		return nil, err
	}
	entry := &flowv1.WorkItemRow{
		Id:              wi.ID,
		Title:           wi.Title,
		InstanceId:      inst.ID,
		InstanceName:    inst.Name,
		ProjectId:       inst.ProjectID,
		TemplateId:      inst.TemplateID,
		CurrentStepId:   wi.CurrentStepID,
		AssignedAgentId: wi.AssignedAgentID,
		Priority:        string(wi.Priority),
		Url:             workItemURL(wi.ID, inst.ProjectID),
		UpdatedAt:       timestamppb.New(wi.UpdatedAt),
		IsTerminal:      proto.Bool(false),
		Tags:            wi.Tags,
	}
	if !wi.CreatedAt.IsZero() {
		entry.CreatedAt = timestamppb.New(wi.CreatedAt)
	}
	fields := map[string]any{}
	if len(wi.Fields) > 0 {
		_ = json.Unmarshal(wi.Fields, &fields)
	}
	entry.Requester, _ = fields["requester"].(string)
	entry.DueAt, _ = fields["due_at"].(string)
	if urls, ok := fields["action_urls"].([]any); ok {
		entry.ActionUrlsCount = int32(len(urls))
	}
	link, err := r.prLink(ctx, inst.ID, fields)
	if err != nil {
		return nil, err
	}
	entry.Pr = link.proto()
	project, err := r.project(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	entry.ProjectName = project.Name
	tpl, err := r.template(ctx, inst.TemplateID)
	if errors.Is(err, domain.ErrNotFound) {
		return entry, nil
	}
	if err != nil {
		return nil, err
	}
	entry.TemplateKey = tpl.key
	if step, ok := tpl.steps[wi.CurrentStepID]; ok {
		entry.Status = step.Name
		entry.Tone = tpl.stepTone(step)
		entry.StepType = string(step.Type)
		entry.IsTerminal = proto.Bool(!tpl.hasOutgoing[step.ID])
	}
	return entry, nil
}
