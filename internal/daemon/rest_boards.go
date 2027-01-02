// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Board step phases.
const (
	boardPhaseOpen       = "open"
	boardPhaseInProgress = "in_progress"
	boardPhaseDone       = "done"
	boardPhaseExcluded   = "excluded"
)

// ListBoardsInput are the filters of GET /v1/boards.
type ListBoardsInput struct {
	InstanceID string `query:"instance_id" doc:"Only the board of this instance (ID or key), whatever its status. Without it, all active instances are listed."`
}

type boardStep struct {
	ID    string `json:"id"`
	Key   string `json:"key"`
	Name  string `json:"name"`
	Type  string `json:"type" enum:"task,gate"`
	Phase string `json:"phase" enum:"open,in_progress,done,excluded" doc:"How items at the step count: excluded is an end step such as Declined or Superseded"`
	Count int    `json:"count" doc:"Items at the step"`
}

type boardSummary struct {
	InstanceID  string      `json:"instance_id"`
	InstanceKey string      `json:"instance_key"`
	Name        string      `json:"name"`
	Status      string      `json:"status"`
	ProjectID   string      `json:"project_id,omitempty"`
	ProjectName string      `json:"project_name,omitempty"`
	Done        int         `json:"done" doc:"Items at an end step, without the excluded ones"`
	Total       int         `json:"total" doc:"All items, without the excluded ones"`
	InProgress  int         `json:"in_progress" doc:"Items at the template's in_progress step, or, if it has none, at any step between the first and the end steps"`
	Excluded    int         `json:"excluded" doc:"Items that ended without being done, for example declined or superseded; not part of done or total"`
	Steps       []boardStep `json:"steps" doc:"All steps of the workflow, in order"`
	UpdatedAt   time.Time   `json:"updated_at" doc:"When an item, or an instance without items, was last updated"`

	Overview *boardOverview `json:"overview,omitempty" doc:"What is blocked and who works on what; only with instance_id"`
}

// boardOverview is what a board's header shows besides the counts.
type boardOverview struct {
	Blocked []boardBlockedItem `json:"blocked" doc:"Items with an open blocker, in step order; finished items are left out"`
	Active  []boardActiveItem  `json:"active" doc:"The items in_progress counts, in step order"`
}

type boardBlockedItem struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	StepID        string         `json:"step_id"`
	Blockers      []boardBlocker `json:"blockers" doc:"The open items blocking it that the caller may read"`
	HiddenBlocker bool           `json:"hidden_blocker" doc:"Whether an open item the caller may not read blocks it too"`
}

type boardBlocker struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	InstanceID string `json:"instance_id"`
}

type boardActiveItem struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	StepID          string `json:"step_id"`
	AssignedAgentID string `json:"assigned_agent_id,omitempty" doc:"Who holds the item; empty when nobody does"`
}

// BoardListOutput is the response of GET /v1/boards.
type BoardListOutput struct {
	Body []boardSummary
}

func registerBoardRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "list-boards",
		Method:      http.MethodGet,
		Path:        "/v1/boards",
		Summary:     "List workflow boards with their progress",
		Description: "One entry per workflow instance with its item counts per step, sorted by project and name. " +
			"Instances whose project the caller may not read work items of are left out. " +
			"With instance_id, the board also has an overview of its blocked items and of who holds the items in progress.",
		Tags: []string{"Instances"},
	}, func(ctx context.Context, input *ListBoardsInput) (*BoardListOutput, error) {
		if err := requireIdentity(ctx, authz); err != nil {
			return nil, err
		}
		boards, err := listBoards(ctx, store, authz, strings.TrimSpace(input.InstanceID))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &BoardListOutput{Body: boards}, nil
	})
}

func listBoards(ctx context.Context, store domain.Store, authz *AuthzService, instanceRef string) ([]boardSummary, error) {
	boards := []boardSummary{}
	// No stored ID contains NUL, and Postgres rejects it in a query.
	if hasNUL(instanceRef) {
		return boards, nil
	}
	all, err := store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	if instanceRef != "" {
		id := instanceIDOf(ctx, store, instanceRef)
		all = slices.DeleteFunc(all, func(i *domain.WorkflowInstance) bool { return i.ID != id })
	} else {
		all = slices.DeleteFunc(all, func(i *domain.WorkflowInstance) bool { return i.Status != domain.InstanceStatusActive })
	}
	instances := authz.ReadableInstances(ctx, "work_item:read", all)

	ids := make([]string, len(instances))
	for i, inst := range instances {
		ids[i] = inst.ID
	}
	counts, err := store.CountWorkItemsByStep(ctx, ids)
	if err != nil {
		return nil, err
	}
	byInstance := map[string][]domain.WorkItemStepCount{}
	for _, c := range counts {
		byInstance[c.InstanceID] = append(byInstance[c.InstanceID], c)
	}

	r := newRefResolver(store, authz)
	for _, inst := range instances {
		project, err := r.project(ctx, inst.ProjectID)
		if err != nil {
			return nil, err
		}
		tpl, err := r.template(ctx, inst.TemplateID)
		if errors.Is(err, domain.ErrNotFound) {
			tpl = newRefTemplate(&domain.WorkflowTemplate{})
		} else if err != nil {
			return nil, err
		}
		b := summarizeBoard(inst, tpl, byInstance[inst.ID])
		b.ProjectName = project.Name
		if instanceRef != "" {
			if b.Overview, err = r.boardOverview(ctx, &b); err != nil {
				return nil, err
			}
		}
		boards = append(boards, b)
	}
	slices.SortFunc(boards, func(a, b boardSummary) int {
		return cmp.Or(
			strings.Compare(strings.ToLower(a.ProjectName), strings.ToLower(b.ProjectName)),
			strings.Compare(a.ProjectID, b.ProjectID),
			strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			strings.Compare(a.InstanceID, b.InstanceID),
		)
	})
	return boards, nil
}

// boardOverview reads the blocked items and the items in progress of a board.
// Blockers may be in any instance: those the caller may not read are only
// reported as hidden, without ID or title.
func (r *refResolver) boardOverview(ctx context.Context, b *boardSummary) (*boardOverview, error) {
	out := &boardOverview{Blocked: []boardBlockedItem{}, Active: []boardActiveItem{}}
	position := make(map[string]int, len(b.Steps))
	ended := make(map[string]bool, len(b.Steps))
	for i, step := range b.Steps {
		position[step.ID] = i
		ended[step.ID] = step.Phase == boardPhaseDone || step.Phase == boardPhaseExcluded
		if step.Phase != boardPhaseInProgress || step.Count == 0 {
			continue
		}
		items, err := r.store.ListWorkItems(ctx, b.InstanceID, step.ID, "", "")
		if err != nil {
			return nil, err
		}
		for _, w := range items {
			out.Active = append(out.Active, boardActiveItem{
				ID: w.ID, Title: w.Title, StepID: step.ID, AssignedAgentID: strings.TrimSpace(w.AssignedAgentID),
			})
		}
	}

	pairs, err := r.store.ListBlockingPairs(ctx, b.InstanceID)
	if err != nil {
		return nil, err
	}
	for _, p := range pairs {
		if ended[p.BlockedStepID] {
			continue
		}
		open, readable, err := r.blocker(ctx, p)
		if err != nil {
			return nil, err
		}
		if !open {
			continue
		}
		// The pairs of an item follow each other.
		if n := len(out.Blocked); n == 0 || out.Blocked[n-1].ID != p.BlockedID {
			out.Blocked = append(out.Blocked, boardBlockedItem{
				ID: p.BlockedID, Title: p.BlockedTitle, StepID: p.BlockedStepID, Blockers: []boardBlocker{},
			})
		}
		item := &out.Blocked[len(out.Blocked)-1]
		if readable {
			item.Blockers = append(item.Blockers, boardBlocker{ID: p.BlockerID, Title: p.BlockerTitle, InstanceID: p.BlockerInstanceID})
		} else {
			item.HiddenBlocker = true
		}
	}
	slices.SortStableFunc(out.Blocked, func(a, b boardBlockedItem) int { return position[a.StepID] - position[b.StepID] })
	return out, nil
}

// blocker reports whether the blocking item of p is open, that is, not at an
// end step of its workflow, and whether the caller may read it.
func (r *refResolver) blocker(ctx context.Context, p domain.BlockingPair) (open, readable bool, err error) {
	inst, err := r.instance(ctx, p.BlockerInstanceID)
	if err != nil {
		return false, false, err
	}
	tpl, err := r.template(ctx, inst.TemplateID)
	switch {
	case err == nil && !tpl.hasOutgoing[p.BlockerStepID]:
		return false, false, nil
	case err != nil && !errors.Is(err, domain.ErrNotFound):
		return false, false, err
	}
	project, err := r.project(ctx, inst.ProjectID)
	if err != nil {
		return false, false, err
	}
	return true, r.authorize(ctx, "work_item:read", project.In(inst)) == nil, nil
}

func summarizeBoard(inst *domain.WorkflowInstance, tpl *refTemplate, counts []domain.WorkItemStepCount) boardSummary {
	b := boardSummary{
		InstanceID: inst.ID, InstanceKey: inst.Key, Name: inst.Name, Status: string(inst.Status),
		ProjectID: inst.ProjectID, Steps: make([]boardStep, 0, len(tpl.ordered)),
	}
	atStep := make(map[string]int, len(counts))
	for _, c := range counts {
		atStep[c.StepID] = c.Count
		b.Total += c.Count
		if c.LastUpdatedAt.After(b.UpdatedAt) {
			b.UpdatedAt = c.LastUpdatedAt
		}
	}
	if len(counts) == 0 {
		b.UpdatedAt = inst.UpdatedAt
	}
	for _, step := range tpl.ordered {
		n := atStep[step.ID]
		phase := tpl.boardPhase(step)
		switch phase {
		case boardPhaseDone:
			b.Done += n
		case boardPhaseInProgress:
			b.InProgress += n
		case boardPhaseExcluded:
			b.Excluded += n
			b.Total -= n
		}
		b.Steps = append(b.Steps, boardStep{
			ID: step.ID, Key: step.Key, Name: step.Name, Type: string(step.Type), Phase: phase, Count: n,
		})
	}
	return b
}

// boardPhase returns how items at step count towards a board's progress.
func (t *refTemplate) boardPhase(step domain.Step) string {
	const inProgressKey = "in_progress"
	isInProgress := func(s domain.Step) bool { return s.Key == inProgressKey }
	switch {
	case !t.hasOutgoing[step.ID] && negativeStep(step):
		return boardPhaseExcluded
	case !t.hasOutgoing[step.ID]:
		return boardPhaseDone
	case isInProgress(step):
		return boardPhaseInProgress
	case domain.IsBlockedStep(step.ID):
		return boardPhaseOpen
	case slices.ContainsFunc(t.ordered, isInProgress), t.ordered[0].ID == step.ID:
		return boardPhaseOpen
	default:
		return boardPhaseInProgress
	}
}
