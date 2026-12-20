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
			"Instances whose project the caller may not read work items of are left out.",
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
	case slices.ContainsFunc(t.ordered, isInProgress), t.ordered[0].ID == step.ID:
		return boardPhaseOpen
	default:
		return boardPhaseInProgress
	}
}
