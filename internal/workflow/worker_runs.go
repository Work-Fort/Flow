// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ItemWorkerRuns returns every worker run of a work item, oldest first.
func (s *Service) ItemWorkerRuns(ctx context.Context, workItemID string) ([]*domain.WorkerRun, error) {
	if _, err := s.store.GetWorkItem(ctx, workItemID); err != nil {
		return nil, err
	}
	return s.store.ListWorkerRuns(ctx, workItemID)
}

// recordRun stores the run of a worker that has started; spawned is its audit
// event. An adopted worker whose run is still open goes on with that one.
func (s *Service) recordRun(ctx context.Context, spec domain.WorkerSpec, h domain.WorkerHandle, spawned domain.AuditEvent, adopted bool) {
	ctx = context.WithoutCancel(ctx)
	if adopted && h.VMID != "" {
		runs, err := s.store.ListWorkerRuns(ctx, spec.WorkItemID)
		if err != nil {
			log.Warn("worker runs not read", "work_item", spec.WorkItemID, "err", err)
		}
		if n := len(runs); n > 0 && runs[n-1].EndedAt == nil && runs[n-1].VMID == h.VMID {
			return
		}
	}
	r := &domain.WorkerRun{
		ID: spawned.ID, WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID, VMID: h.VMID,
		SpawnedAt: spawned.OccurredAt, Model: workerModel(spec),
	}
	if err := s.store.AddWorkerRun(ctx, r); err != nil {
		log.Warn("worker run not recorded", "work_item", spec.WorkItemID, "err", err)
	}
}

// endRun ends the item's open run, if it has one, now or at end.EndedAt.
func (s *Service) endRun(ctx context.Context, itemID string, end domain.WorkerRunEnd) {
	if end.EndedAt == nil {
		end.EndedAt = timePtr(s.workers.now())
	}
	if err := s.store.EndWorkerRun(context.WithoutCancel(ctx), itemID, end); err != nil {
		log.Warn("end of worker run not recorded", "work_item", itemID, "outcome", end.Outcome, "err", err)
	}
}

// workerModel returns the model a worker was started with, or "" if Flow does
// not know it.
func workerModel(spec domain.WorkerSpec) string {
	if spec.Routing != nil && spec.Routing.Model != "" {
		return spec.Routing.Model
	}
	if spec.AgentProviderID == "" {
		return ""
	}
	for _, kind := range []domain.AgentProviderKind{domain.AgentProviderClaude, domain.AgentProviderAntigravity, domain.AgentProviderGitHubCopilot} {
		if si, ok := kind.SignIn(); ok && spec.SignIn != nil && si.ACPMode == spec.Env[envACPMode] {
			return spec.Env[si.ModelEnv]
		}
	}
	return spec.Env["ADJUTANT_NATIVE_MODEL"]
}

// runEndOfMove is the end of a run whose item left its worker steps. It is a
// hand-in if the item took one of its step's own transitions, and not backwards.
func runEndOfMove(tmpl *domain.WorkflowTemplate, fromStepID, toStepID, transitionID string) domain.WorkerRunEnd {
	end := domain.WorkerRunEnd{Outcome: domain.WorkerRunWithdrawn, TransitionID: transitionID}
	own := slices.ContainsFunc(tmpl.Transitions, func(t domain.Transition) bool { return t.ID == transitionID && t.FromStepID == fromStepID })
	position := map[string]int{}
	for _, st := range tmpl.Steps {
		position[st.ID] = st.Position
	}
	if own && position[toStepID] >= position[fromStepID] {
		end.Outcome = domain.WorkerRunHandedIn
	}
	return end
}

func runEndOfDeath(p deathPayload) domain.WorkerRunEnd {
	end := domain.WorkerRunEnd{Outcome: domain.WorkerRunCrashed, EndedAt: p.StoppedAt, ExitCode: p.ExitCode, Reason: p.ExitReason}
	if timedOut(p) {
		end.Outcome = domain.WorkerRunTimeout
	}
	return end
}

// timeoutLogLines is how many of a worker's last log lines are searched for its
// timeout message, so that the same text in its earlier output does not count.
const timeoutLogLines = 5

// timedOut reports whether a worker died of a time limit. Nexus names its own
// limits as the reason. Adjutant exits with code 1 as for other failures, and
// only its last log line says that it was the time.
func timedOut(p deathPayload) bool {
	if p.ExitReason == "max_duration" || p.ExitReason == "idle_timeout" {
		return true
	}
	if p.ExitCode == nil || *p.ExitCode != 1 {
		return false
	}
	end := tailLines(p.LogTail, timeoutLogLines)
	return strings.Contains(end, "adjutant-acp: worker: worker timeout (") || strings.Contains(end, "adjutant-acp: worker: turn idle timeout (")
}
