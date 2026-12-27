// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
)

// EnvWorkerRunID is the worker env variable that holds the ID of the worker's run
// (domain.WorkerRun.ID). Flow sets it on every start, over any configured value.
const EnvWorkerRunID = "FLOW_WORKER_RUN_ID"

// newWorkerRunID mints the ID of a worker run.
func newWorkerRunID() string {
	return "run_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

// canonicalTeam returns the Hive ID of the team that spec's worker is for, which
// the instance may name by its slug. If Hive cannot tell, it is what the
// instance has: a worker start does not depend on it.
func (s *Service) canonicalTeam(ctx context.Context, spec domain.WorkerSpec) string {
	if spec.TeamID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, teamLookupTimeout)
	defer cancel()
	id, err := HiveTeamID(ctx, s.teamDirectory, spec.TeamID)
	if err != nil {
		log.Warn("team of the worker run not resolved; recording it as the instance has it", "work_item", spec.WorkItemID, "team", spec.TeamID, "err", err)
		return spec.TeamID
	}
	return id
}

// spawnedRun returns the run of a worker that has started. open means that it is
// stored already: an adopted worker whose run is still open goes on with that one.
func (s *Service) spawnedRun(ctx context.Context, spec domain.WorkerSpec, h domain.WorkerHandle, adopted bool) (run *domain.WorkerRun, open bool) {
	if adopted {
		runs, err := s.store.ListWorkerRuns(context.WithoutCancel(ctx), spec.WorkItemID)
		if err != nil {
			log.Warn("worker runs not read", "work_item", spec.WorkItemID, "err", err)
		}
		if n := len(runs); n > 0 && runs[n-1].EndedAt == nil &&
			(runs[n-1].ID == spec.RunID || h.VMID != "" && runs[n-1].VMID == h.VMID) {
			return runs[n-1], true
		}
	}
	return &domain.WorkerRun{
		ID: cmp.Or(spec.RunID, newWorkerRunID()), WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID,
		ProjectID: spec.ProjectID, TeamID: spec.TeamID, VMID: h.VMID, Model: workerModel(spec),
	}, false
}

// recordRun stores the run of a worker that has started.
func (s *Service) recordRun(ctx context.Context, r *domain.WorkerRun) {
	if err := s.store.AddWorkerRun(context.WithoutCancel(ctx), r); err != nil {
		log.Warn("worker run not recorded", "work_item", r.WorkItemID, "run", r.ID, "err", err)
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
