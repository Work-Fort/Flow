// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// configuredNodes returns the runtime's nodes, or nil if it has none.
func (s *Service) configuredNodes() []string {
	if s.workers == nil {
		return nil
	}
	l, ok := s.workers.launcher.(domain.WorkerNodeLister)
	if !ok {
		return nil
	}
	return l.WorkerNodes()
}

// nodeConfigured reports whether the runtime still has node, or has no nodes to
// compare it with.
func (s *Service) nodeConfigured(node string) bool {
	nodes := s.configuredNodes()
	return len(nodes) == 0 && (s.nexusSettings() == nil || s.workers == nil || !s.workers.limitsResources) || slices.Contains(nodes, normalizeNode(node))
}

// candidateNodes returns the nodes that a config with node_url pinned and
// node_urls several lets workers start on. It is empty if the runtime has no nodes.
func (s *Service) candidateNodes(pinned string, several []string) []string {
	if node := normalizeNode(pinned); node != "" {
		return []string{node}
	}
	if len(several) == 0 {
		return s.configuredNodes()
	}
	var nodes []string
	for _, n := range several {
		if n = normalizeNode(n); n != "" && !slices.Contains(nodes, n) {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

// startNodes returns the nodes that the worker of spec can start on: that of its
// kept workspace, or else those of its config.
func (s *Service) startNodes(ctx context.Context, spec domain.WorkerSpec) []string {
	if spec.KeepWorkspace {
		node, err := s.lastWorkerNode(ctx, spec.WorkItemID, spec.InstanceID)
		if err != nil {
			log.Warn("node of the kept workspace not read", "work_item", spec.WorkItemID, "err", err)
		}
		if node = normalizeNode(node); node != "" && s.nodeConfigured(node) {
			return []string{node}
		}
	}
	return s.candidateNodes(spec.NodeURL, spec.NodeURLs)
}

// withoutNodes returns spec without the nodes avoid, unless none would be left, and
// the nodes it left out. A kept workspace decides on the node by itself.
func (s *Service) withoutNodes(spec domain.WorkerSpec, avoid []string) (_ domain.WorkerSpec, skipped []string) {
	if spec.KeepWorkspace || len(avoid) == 0 {
		return spec, nil
	}
	nodes := s.candidateNodes(spec.NodeURL, spec.NodeURLs)
	left := slices.DeleteFunc(slices.Clone(nodes), func(n string) bool { return slices.Contains(avoid, n) })
	if len(left) > 0 && len(left) < len(nodes) {
		spec.NodeURL, spec.NodeURLs = "", left
		return spec, slices.DeleteFunc(slices.Clone(nodes), func(n string) bool { return slices.Contains(left, n) })
	}
	return spec, nil
}

// waitForSkipped returns the error of a start that was not tried on the nodes
// skipped. If the others were full, down or without its drives or account, it can
// still start on a skipped one, so it waits for those too instead of failing.
func waitForSkipped(err error, skipped []string) error {
	if err == nil || len(skipped) == 0 {
		return err
	}
	var full *domain.WorkerCapacityError
	switch {
	case errors.As(err, &full):
		return &domain.WorkerCapacityError{Nodes: slices.Concat(full.Nodes, skipped), Err: err}
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrRuntimeUnavailable), errors.Is(err, domain.ErrCredentialShareRefused):
		// Not wrapped: what it says holds for the other nodes only.
		return &domain.WorkerCapacityError{Nodes: skipped, Err: fmt.Errorf("%w: other starts go first there; elsewhere: %v", domain.ErrWorkerCapacity, err)}
	}
	return err
}

// checkWorkerNodes refuses a runtime config that sets both node_url and
// node_urls, or names a node that is not one of --nexus-urls.
func (s *Service) checkWorkerNodes(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	var pinned string
	var several []string
	_ = json.Unmarshal(fields["node_url"], &pinned)
	if v, ok := fields["node_urls"]; ok && json.Unmarshal(v, &several) != nil {
		return fmt.Errorf("%w: runtime config: node_urls must be a list of URLs", domain.ErrValidation)
	}
	if strings.TrimSpace(pinned) != "" && len(several) > 0 {
		return fmt.Errorf("%w: runtime config: set node_url or node_urls, not both", domain.ErrValidation)
	}
	for _, n := range several {
		if normalizeNode(n) == "" {
			return fmt.Errorf("%w: runtime config: node_urls has an empty entry", domain.ErrValidation)
		}
		if !s.nodeConfigured(n) {
			return fmt.Errorf("%w: runtime config: node_urls: %q is not one of the Nexus nodes for workers (nexus_urls)", domain.ErrValidation, n)
		}
	}
	if normalizeNode(pinned) != "" && !s.nodeConfigured(pinned) {
		return fmt.Errorf("%w: runtime config: node_url: %q is not one of the Nexus nodes for workers (nexus_urls)", domain.ErrValidation, pinned)
	}
	return nil
}

// workerNode returns the node to look for the item's latest worker on: the one
// that its run recorded, which a later change of the instance's config does not
// move. Only without a record is it the config's node_url; empty means any node. h
// is the item's history, or nil to read it if it is needed.
//
// A recorded node that was taken out of --nexus-urls cannot be asked any more and
// does not count, so that the item can go on without it.
func (s *Service) workerNode(ctx context.Context, item *domain.WorkItem, cfg runtimeInstanceConfig, h *workerHistory) string {
	if node := s.recordedNode(ctx, item, h); node != "" && s.nodeConfigured(node) {
		return node
	}
	return strings.TrimSpace(cfg.NodeURL)
}

func (s *Service) recordedNode(ctx context.Context, item *domain.WorkItem, h *workerHistory) string {
	run, err := s.latestRun(ctx, item.ID)
	if err != nil {
		log.Warn("worker runs not read", "work_item", item.ID, "err", err)
	}
	if run != nil && (run.NodeURL != "" || run.Outcome == domain.WorkerRunPending) {
		return run.NodeURL
	}
	// A run from before migration 079, or one that started no worker.
	if h == nil {
		hist, err := s.workerHistories(ctx, item.InstanceID)
		if err != nil {
			log.Warn("worker node: audit history", "work_item", item.ID, "err", err)
			return ""
		}
		if h = hist[item.ID]; h == nil {
			return ""
		}
	}
	if h.spawned == nil || run != nil && !spawnedRunIs(h.spawned, run.ID) {
		return ""
	}
	return spawnedRouting(h.spawned).Node
}

// spawnedRunIs reports whether a worker_spawned event is about the run runID.
func spawnedRunIs(spawned *domain.AuditEvent, runID string) bool {
	var p struct {
		RunID string `json:"worker_run_id"`
	}
	_ = json.Unmarshal(spawned.Payload, &p)
	return spawned.ID == runID || p.RunID == runID // see WorkerRun.ID
}

// latestRun returns the item's latest run, or nil.
func (s *Service) latestRun(ctx context.Context, itemID string) (*domain.WorkerRun, error) {
	runs, err := s.store.ListWorkerRuns(context.WithoutCancel(ctx), itemID)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return runs[len(runs)-1], nil
}

// lastWorkerNode returns the node of the item's latest worker, which is where its
// kept workspace is.
func (s *Service) lastWorkerNode(ctx context.Context, itemID, instanceID string) (string, error) {
	runs, err := s.store.ListWorkerRuns(ctx, itemID)
	if err != nil {
		return "", err
	}
	hist, err := s.workerHistories(ctx, instanceID)
	if err != nil {
		return "", err
	}
	var spawned *domain.AuditEvent
	if h := hist[itemID]; h != nil {
		spawned = h.spawned
	}
	for _, r := range slices.Backward(runs) {
		if r.NodeURL != "" {
			return r.NodeURL, nil
		}
		if spawned != nil && spawnedRunIs(spawned, r.ID) {
			break
		}
	}
	return spawnedRouting(spawned).Node, nil
}

// teardownNode returns the node to remove the worker of rec from. The start of
// that worker may have been running still when rec was stored, so its run knows
// better.
func (s *Service) teardownNode(ctx context.Context, rec *domain.WorkerTeardown) string {
	run, err := s.latestRun(ctx, rec.WorkItemID)
	if err != nil {
		log.Warn("worker runs not read", "work_item", rec.WorkItemID, "err", err)
	}
	if run == nil || run.NodeURL == "" || !s.nodeConfigured(run.NodeURL) {
		return rec.NodeURL
	}
	return run.NodeURL
}

// recordRunNode stores the node of a run, whose worker is about to start there or
// was found running there.
func (s *Service) recordRunNode(ctx context.Context, itemID, runID, node string) {
	if node == "" {
		return
	}
	if err := s.store.SetWorkerRunNode(context.WithoutCancel(ctx), runID, normalizeNode(node)); err != nil {
		log.Warn("node of the worker run not recorded", "work_item", itemID, "run", runID, "node", node, "err", err)
	}
}

// findStarted looks for the worker that an earlier try of the start q may have
// left running, where that try put it, and pins spec to its node if it runs. It
// returns ErrRuntimeUnavailable while that node cannot tell: a start on another
// node could then be a second worker of the item.
func (s *Service) findStarted(ctx context.Context, q *domain.QueuedSpawn, spec domain.WorkerSpec) (_ domain.WorkerSpec, runningVM string, running bool, err error) {
	node := ""
	if r, err := s.openRun(ctx, q.WorkItemID); err == nil && r != nil && r.ID == q.RunID && s.nodeConfigured(r.NodeURL) {
		node = r.NodeURL
	}
	if node == "" && q.WaitingFor != domain.SpawnWaitStart {
		return spec, "", false, nil // no try got as far as a start
	}
	at := node
	if at == "" {
		at = spec.NodeURL
	}
	st, err := s.workers.inspector.InspectWorker(ctx, q.WorkItemID, at)
	switch {
	case err == nil && st.State == domain.WorkerStateRunning:
		if at := normalizeNode(st.Node); at != "" && slices.Contains(s.configuredNodes(), at) {
			spec.NodeURL, spec.NodeURLs = at, nil
		}
		return spec, st.VMID, true, nil
	case err != nil && node != "" && !errors.Is(err, domain.ErrNotFound):
		return spec, "", false, fmt.Errorf("the worker may run on %s already: %w: %w", node, err, domain.ErrRuntimeUnavailable)
	}
	return spec, "", false, nil
}
