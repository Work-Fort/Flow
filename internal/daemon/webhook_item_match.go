// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

var workItemRefPattern = regexp.MustCompile(`\bwi_[0-9a-fA-F]{4,}\b`)

// forgeRef is the pull request or issue that a forge webhook reports.
type forgeRef struct {
	adapter      string // "combine" or "github"
	serviceType  string // "pull_request" or "issue"
	repo         string
	extID        string // "<repo>#<number>"
	sourceBranch string // pull requests only; may be empty
}

// findLinkedOrReferencedItem returns the work item that ref belongs to: the
// item linked to it, else the first item named in text that may take it (see
// mayClaim). A pull request or issue often names items of other repositories,
// so a mention alone never decides. An item linked to ref that belongs to
// another repository is passed over too: its fields describe other work.
func findLinkedOrReferencedItem(ctx context.Context, items domain.WorkItemStore, ref forgeRef, text string) *domain.WorkItem {
	if wi, err := items.FindWorkItemByExternalLink(ctx, ref.adapter, ref.serviceType, ref.extID); err == nil && wi != nil {
		repo := itemRepo(ctx, items, wi, ref.adapter)
		if repo == "" || sameRepo(repo, ref.repo) {
			return wi
		}
		log.Debug("webhook: linked item belongs to another repository", "ref", ref.extID, "work_item", wi.ID, "item_repo", repo)
	}
	seen := map[string]bool{}
	for _, id := range workItemRefPattern.FindAllString(text, -1) {
		if seen[id] {
			continue
		}
		seen[id] = true
		wi, err := items.GetWorkItem(ctx, id)
		if err != nil || wi == nil {
			continue
		}
		if mayClaim(ctx, items, wi, ref) {
			return wi
		}
		log.Debug("webhook: mentioned item not matched", "ref", ref.extID, "work_item", wi.ID)
	}
	return nil
}

// mayClaim reports whether an item that is only mentioned may be linked to
// ref: it belongs to ref's repository, works on no other branch and has no
// other link of the same kind. It refuses when it cannot tell.
func mayClaim(ctx context.Context, items domain.WorkItemStore, wi *domain.WorkItem, ref forgeRef) bool {
	if !sameRepo(itemRepo(ctx, items, wi, ref.adapter), ref.repo) {
		return false
	}
	if ref.adapter == "combine" && ref.serviceType == "pull_request" &&
		branchConflicts(decodeJSONMap(wi.Fields), ref.sourceBranch) {
		return false
	}
	links, err := items.ListExternalLinks(ctx, wi.ID)
	if err != nil {
		return false
	}
	for _, l := range links {
		if l.Adapter == ref.adapter && l.ServiceType == ref.serviceType && !strings.EqualFold(l.ExternalID, ref.extID) {
			return false
		}
	}
	return true
}

// itemRepo returns the repository a work item belongs to on adapter: its
// <adapter>_repo field, else its instance's config for adapter, else (Combine
// only) the instance's runtime config. It is "" when none is known.
func itemRepo(ctx context.Context, items domain.WorkItemStore, wi *domain.WorkItem, adapter string) string {
	if repo := fieldString(decodeJSONMap(wi.Fields), adapter+"_repo"); repo != "" {
		return repo
	}
	instances, ok := items.(domain.InstanceStore)
	if !ok {
		return ""
	}
	inst, err := instances.GetInstance(ctx, wi.InstanceID)
	if err != nil || inst == nil {
		return ""
	}
	if repo := integrationRepo(inst, adapter); repo != "" {
		return repo
	}
	if adapter == "combine" {
		// The runtime repo may be a path; workers use its last element.
		if repo := normalizeRepo(integrationRepo(inst, "runtime")); repo != "" {
			return path.Base(repo)
		}
	}
	return ""
}

func normalizeRepo(repo string) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	return strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
}

// sameRepo compares repository names; an unknown ("") one matches nothing.
func sameRepo(a, b string) bool {
	a, b = normalizeRepo(a), normalizeRepo(b)
	return a != "" && a == b
}

// branchConflicts reports whether an item's combine_branch is set and is not
// branch. An unknown branch does not conflict.
func branchConflicts(fields map[string]any, branch string) bool {
	trim := func(s string) string { return strings.TrimPrefix(strings.TrimSpace(s), "refs/heads/") }
	have, branch := trim(fieldString(fields, "combine_branch")), trim(branch)
	return have != "" && branch != "" && have != branch
}

// patchWebhookFields merges set into the item's stored fields, so that a
// webhook never reverts a change made to other fields meanwhile. The keys in
// identity say where the item's work lives: they are only filled in when the
// item has none.
func patchWebhookFields(ctx context.Context, items domain.WorkItemStore, wi *domain.WorkItem, set, identity map[string]any) {
	fields := decodeJSONMap(wi.Fields)
	patch := make(map[string]json.RawMessage, len(set)+len(identity))
	add := func(k string, v any) {
		if raw, err := json.Marshal(v); err == nil {
			patch[k] = raw
		}
	}
	for k, v := range set {
		add(k, v)
	}
	for k, v := range identity {
		if fieldString(fields, k) == "" {
			add(k, v)
		}
	}
	if _, err := items.PatchWorkItem(ctx, wi.ID, &domain.WorkItemPatch{FieldsPatch: patch}); err != nil {
		log.Warn("webhook: update work item fields failed", "work_item", wi.ID, "err", err)
	}
}
