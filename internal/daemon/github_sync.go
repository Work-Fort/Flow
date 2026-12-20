// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// GitHubReconciler periodically polls open GitHub pull request external links
// for deployments without public internet webhook ingress and reconciles merged
// PRs into Flow via SyncGitHubPullRequest("system:github-sync").
type GitHubReconciler struct {
	store    domain.Store
	svc      *workflow.Service
	interval time.Duration
	loops    *liveness.Loops
}

// NewGitHubReconciler creates a GitHubReconciler.
func NewGitHubReconciler(store domain.Store, svc *workflow.Service, interval time.Duration) *GitHubReconciler {
	return &GitHubReconciler{
		store:    store,
		svc:      svc,
		interval: interval,
	}
}

// WithLoops tracks the reconciler's ticks in l. Returns r for chaining.
func (r *GitHubReconciler) WithLoops(l *liveness.Loops) *GitHubReconciler {
	r.loops = l
	return r
}

// Run ticks every Interval until ctx is canceled.
func (r *GitHubReconciler) Run(ctx context.Context) {
	if r.interval <= 0 || r.store == nil || r.svc == nil {
		return
	}
	// Each pull request read is a tick, so one read is the longest silence.
	r.loops.Add(liveness.GitHubSync, r.interval, 5*time.Minute)
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.ReconcileOnce(ctx)
			r.loops.Beat(liveness.GitHubSync)
		}
	}
}

// ReconcileOnce inspects every GitHub pull_request external link and polls open
// PRs to apply opt-in merge close-outs.
func (r *GitHubReconciler) ReconcileOnce(ctx context.Context) int {
	if r.store == nil || r.svc == nil {
		return 0
	}
	links, err := r.store.ListExternalLinksByAdapter(ctx, "github", "pull_request")
	if err != nil {
		log.Warn("github reconciler: list links failed", "err", err)
		return 0
	}
	seenItems := make(map[string]struct{}, len(links))
	polled := 0
	for _, link := range links {
		if _, done := seenItems[link.WorkItemID]; done {
			continue
		}
		seenItems[link.WorkItemID] = struct{}{}

		wi, err := r.store.GetWorkItem(ctx, link.WorkItemID)
		if err != nil || wi == nil {
			continue
		}
		if shouldSkipPRSync(wi.Fields) {
			continue
		}
		polled++
		if _, _, err := r.svc.SyncGitHubPullRequest(ctx, wi.ID, "system:github-sync"); err != nil {
			log.Debug("github reconciler: sync item failed", "work_item", wi.ID, "err", err)
		}
		r.loops.Beat(liveness.GitHubSync)
	}
	return polled
}

func shouldSkipPRSync(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false
	}
	if merged, ok := fields["github_pr_merged"].(bool); ok && merged {
		return true
	}
	if state, ok := fields["github_pr_state"].(string); ok && state == "closed" {
		return true
	}
	return false
}
