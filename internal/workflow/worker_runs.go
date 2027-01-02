// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
)

// EnvWorkerRunID is the worker env variable that holds the ID of the worker's run
// (domain.WorkerRun.ID). Flow sets it on every start, over any configured value.
const EnvWorkerRunID = "FLOW_WORKER_RUN_ID"

// EnvTeamID and EnvProjectID hold the team and project of the worker's run, set
// like EnvWorkerRunID. They are not set if the run has none.
const (
	EnvTeamID    = "FLOW_TEAM_ID"
	EnvProjectID = "FLOW_PROJECT_ID"
)

// EnvRecoveryBranch and EnvRecoveryCommit name the commit that an earlier worker of
// the item pushed when its host was taken away. They are not set if there is none.
const (
	EnvRecoveryBranch = "FLOW_RECOVERY_BRANCH"
	EnvRecoveryCommit = "FLOW_RECOVERY_COMMIT"
)

// reservedRunEnv are the variables that say which run a worker is, and what
// Flow and the worker's runner know about it. No config may set them.
var reservedRunEnv = []string{EnvWorkerRunID, EnvTeamID, EnvProjectID, EnvRecoveryBranch, EnvRecoveryCommit, domain.EnvIsolatedTranscripts, domain.EnvAllotSingleRun}

// withRunOf gives spec the run of start, in its env too, over anything that was
// configured. domain.EnvIsolatedTranscripts is left to the launcher, which knows
// what it mounts.
func withRunOf(spec, start domain.WorkerSpec) domain.WorkerSpec {
	env := make(map[string]string, len(spec.Env)+5)
	maps.Copy(env, spec.Env)
	for _, k := range reservedRunEnv {
		delete(env, k)
	}
	spec.RunID, spec.TeamID, spec.ProjectID, spec.Recovery = start.RunID, start.TeamID, start.ProjectID, start.Recovery
	set := map[string]string{EnvWorkerRunID: spec.RunID, EnvTeamID: spec.TeamID, EnvProjectID: spec.ProjectID}
	if r := spec.Recovery; r != nil {
		set[EnvRecoveryBranch], set[EnvRecoveryCommit] = r.Branch, r.CommitSHA
	}
	for k, v := range set {
		if v != "" {
			env[k] = v
		}
	}
	spec.Env = env
	return spec
}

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

// openRun returns the item's run that has not ended, or nil.
func (s *Service) openRun(ctx context.Context, itemID string) (*domain.WorkerRun, error) {
	runs, err := s.store.ListWorkerRuns(context.WithoutCancel(ctx), itemID)
	if err != nil {
		return nil, err
	}
	if n := len(runs); n > 0 && runs[n-1].EndedAt == nil {
		return runs[n-1], nil
	}
	return nil, nil
}

// addPendingRun stores the run of a worker that is about to start and returns
// spec with the project and team of the run, which stay those of its first try.
// runningVM is the VM of a worker that is known to run already, if any: if that
// one has an open run, nothing is stored, as it goes on.
//
// No worker starts without its run, so a failure is one to try again.
func (s *Service) addPendingRun(ctx context.Context, spec domain.WorkerSpec, runningVM string) (domain.WorkerSpec, error) {
	if runningVM != "" {
		if r, err := s.openRun(ctx, spec.WorkItemID); err == nil && r != nil && r.VMID == runningVM {
			return spec, nil
		}
	}
	r := &domain.WorkerRun{
		ID: spec.RunID, WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID, ProjectID: spec.ProjectID, TeamID: spec.TeamID,
		SpawnedAt: time.Now().UTC(), Model: workerModel(spec), WorkerRunEnd: domain.WorkerRunEnd{Outcome: domain.WorkerRunPending},
	}
	if spec.KeepWorkspace {
		r.NodeURL = normalizeNode(spec.WorkspaceNode) // it starts nowhere else
	}
	if err := s.store.AddWorkerRun(context.WithoutCancel(ctx), r); err != nil {
		return spec, fmt.Errorf("store the worker's run: %w: %w", err, domain.ErrRuntimeUnavailable)
	}
	spec.ProjectID, spec.TeamID = r.ProjectID, r.TeamID
	return spec, nil
}

// spawnedRun returns the run of a worker that has started. open means that it is
// stored as running already: an adopted worker whose run is still open goes on with that one.
func (s *Service) spawnedRun(ctx context.Context, spec domain.WorkerSpec, h domain.WorkerHandle, adopted bool) (run *domain.WorkerRun, open bool) {
	if adopted {
		r, err := s.openRun(ctx, spec.WorkItemID)
		if err != nil {
			log.Warn("worker runs not read", "work_item", spec.WorkItemID, "err", err)
		}
		if r != nil && r.Outcome == domain.WorkerRunRunning && (r.ID == spec.RunID || h.VMID != "" && r.VMID == h.VMID) {
			return r, true
		}
	}
	return &domain.WorkerRun{
		ID: cmp.Or(spec.RunID, newWorkerRunID()), WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID,
		ProjectID: spec.ProjectID, TeamID: spec.TeamID, VMID: h.VMID, NodeURL: normalizeNode(h.Node), Model: workerModel(spec),
	}, false
}

// recordRun stores that the worker of a run has started.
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

// endStartedRun is endRun that leaves a run alone whose worker is not known to
// have started.
func (s *Service) endStartedRun(ctx context.Context, itemID string, end domain.WorkerRunEnd) {
	if r, err := s.openRun(ctx, itemID); err == nil && r != nil && r.Outcome == domain.WorkerRunPending {
		return
	}
	s.endRun(ctx, itemID, end)
}

// endRunOfMove is endRun once no start of the item is in progress. A worker that
// never started has handed nothing in.
func (s *Service) endRunOfMove(ctx context.Context, itemID string, end domain.WorkerRunEnd) {
	if r, err := s.openRun(ctx, itemID); err == nil && r != nil && r.Outcome == domain.WorkerRunPending && end.Outcome == domain.WorkerRunHandedIn {
		end.Outcome = domain.WorkerRunWithdrawn
	}
	s.endRun(ctx, itemID, end)
}

// endPendingRun ends the run runID if its worker has not started.
func (s *Service) endPendingRun(ctx context.Context, itemID, runID string, end domain.WorkerRunEnd) {
	r, err := s.openRun(ctx, itemID)
	if err != nil {
		log.Warn("worker runs not read", "work_item", itemID, "err", err)
		return
	}
	if r != nil && r.ID == runID && r.Outcome == domain.WorkerRunPending {
		s.endRun(ctx, itemID, end)
	}
}

// endLostRun ends the item's open run after its worker was removed, unless the
// run is that of a start which is still to be tried.
func (s *Service) endLostRun(ctx context.Context, itemID string) {
	if r, err := s.openRun(ctx, itemID); err == nil && r != nil && r.Outcome == domain.WorkerRunPending {
		if q, err := s.store.GetQueuedSpawn(ctx, itemID); err == nil && q.RunID == r.ID {
			return
		}
	}
	s.endRun(ctx, itemID, domain.WorkerRunEnd{Outcome: domain.WorkerRunUnknown})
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
	switch {
	case p.Preempted:
		end.Outcome = domain.WorkerRunPreempted
	case timedOut(p):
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
