// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// wipTipTimeout bounds one look at an item's wip branch in Combine.
const wipTipTimeout = 5 * time.Second

// WithWorkerSaveGrace sets how long a worker may take to end, and to save its
// unpushed work, on an operator's stop or restart. 0 keeps the default.
func (s *Service) WithWorkerSaveGrace(d time.Duration) *Service {
	if s.workers != nil && d > 0 {
		s.workers.saveGrace = d
	}
	return s
}

// WorkerWorkSave is what Flow saw of an item's wip branch around an operator's
// stop. It is the payload of worker_work_save.
type WorkerWorkSave struct {
	StopID string `json:"stop_id"`
	Branch string `json:"branch"`
	// Pushed is only true if the branch was created or moved while the worker was
	// stopping.
	Pushed bool `json:"pushed"`
	// Commit is the tip of the branch after the stop, also if it is older.
	Commit string `json:"commit,omitempty"`
	// Error says why Flow cannot tell, or that the stop itself failed.
	Error string     `json:"error,omitempty"`
	At    *time.Time `json:"at,omitempty"`
}

// WorkerWipBranch is an item's wip branch in Combine.
type WorkerWipBranch struct {
	Repo   string `json:"repo"`
	Name   string `json:"name"`
	Commit string `json:"commit,omitempty"`
	// Error says why Flow could not look for the branch.
	Error string `json:"error,omitempty"`
}

func (h *workerHistory) savedWork() *WorkerWorkSave {
	if h.workSave == nil {
		return nil
	}
	var p WorkerWorkSave
	if json.Unmarshal(h.workSave.Payload, &p) != nil {
		return nil
	}
	p.At = timePtr(h.workSave.OccurredAt)
	return &p
}

func (s *Service) describeStop(res *WorkerActionResult, stopID string) {
	res.StopID, res.WipBranch = stopID, domain.WipBranch(res.WorkItemID)
	res.StopGraceSec = int(s.workers.saveGrace.Seconds())
}

func wipRepo(cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) string {
	return firstNonEmpty(stringField(item.Fields, "combine_repo"), instanceConfig(inst, "combine").Repo, strings.TrimSpace(cfg.Repo))
}

// wipTip returns the commit of an item's wip branch, or "" if there is none.
func (s *Service) wipTip(ctx context.Context, repo, itemID string) (string, error) {
	cmp, ok := s.forges.Comparer("combine")
	if !ok {
		return "", errors.New("no Combine connection is configured")
	}
	if repo == "" {
		return "", errors.New("no Combine repository is known for this item")
	}
	ctx, cancel := context.WithTimeout(ctx, wipTipTimeout)
	defer cancel()
	tip, err := cmp.BranchTip(ctx, repo, domain.WipBranch(itemID))
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read branch %s of %s in Combine: %w", domain.WipBranch(itemID), repo, err)
	}
	return normalizeSHA(tip), nil
}

// wipBranch returns an item's wip branch, or nil if there is none or nowhere to
// look for it.
func (s *Service) wipBranch(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem) *WorkerWipBranch {
	repo := wipRepo(cfg, inst, item)
	if _, ok := s.forges.Comparer("combine"); !ok || repo == "" {
		return nil
	}
	tip, err := s.wipTip(ctx, repo, item.ID)
	if err == nil && tip == "" {
		return nil
	}
	b := &WorkerWipBranch{Repo: repo, Name: domain.WipBranch(item.ID), Commit: tip}
	if err != nil {
		b.Error = err.Error()
	}
	return b
}

// watchWorkSave looks at the item's wip branch before its worker is stopped. The
// returned function, called with the result of the stop, looks again and records
// whether the worker pushed. Only a change between the two counts: the branch can
// be left from an earlier worker.
func (s *Service) watchWorkSave(ctx context.Context, inst *domain.WorkflowInstance, rec *domain.WorkerTeardown) func(stopErr error) {
	var repo string
	item, err := s.store.GetWorkItem(ctx, rec.WorkItemID)
	if err == nil {
		cfg, _ := runtimeConfig(inst)
		repo = wipRepo(cfg, inst, item)
	}
	before, beforeErr := s.wipTip(ctx, repo, rec.WorkItemID)
	return func(stopErr error) {
		after, afterErr := s.wipTip(ctx, repo, rec.WorkItemID)
		p := struct {
			WorkItemID string `json:"work_item_id"`
			WorkerWorkSave
		}{rec.WorkItemID, WorkerWorkSave{StopID: rec.Token, Branch: domain.WipBranch(rec.WorkItemID), Commit: after}}
		problem := errors.Join(beforeErr, afterErr)
		p.Pushed = problem == nil && after != "" && after != before
		if stopErr != nil {
			problem = errors.Join(problem, fmt.Errorf("the runtime did not confirm the stop: %w", stopErr))
		}
		if problem != nil {
			p.Error = problem.Error()
		}
		log.Info("worker stopped by an operator", "work_item", rec.WorkItemID, "work_saved", p.Pushed, "branch", p.Branch, "commit", p.Commit, "err", problem)
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerWorkSave, WorkflowID: rec.InstanceID, Payload: mustMarshalJSON(p)})
	}
}
