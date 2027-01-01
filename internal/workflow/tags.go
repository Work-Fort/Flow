// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// EditWorkItem is PatchWorkItem for an edit actor asked for. It records what
// changed in the audit log, unless nothing did.
func (s *Service) EditWorkItem(ctx context.Context, id string, patch *domain.WorkItemPatch, actor string) (*domain.WorkItem, error) {
	before, err := s.store.GetWorkItem(ctx, id)
	if err != nil {
		return nil, err
	}
	updated, err := s.PatchWorkItem(withEditor(ctx, actor), id, patch)
	if err != nil {
		return nil, err
	}
	change := patch.ChangeBetween(before, updated)
	if change.Empty() {
		return updated, nil
	}
	payload := map[string]any{"work_item_id": id, "changed": change.Changed}
	if len(change.Fields) > 0 {
		payload["fields"] = change.Fields
	}
	if len(change.TagsAdded)+len(change.TagsRemoved) > 0 {
		payload["tags"] = append([]string{}, updated.Tags...)
		payload["tags_added"] = append([]string{}, change.TagsAdded...)
		payload["tags_removed"] = append([]string{}, change.TagsRemoved...)
	}
	inst, err := s.store.GetInstance(ctx, updated.InstanceID)
	if err != nil {
		log.Warn("audit a work item edit: load its instance", "work_item", id, "err", err)
	}
	s.recordAudit(context.WithoutCancel(ctx), inst, domain.AuditEvent{
		Type: domain.AuditEventWorkItemUpdated, AgentID: actor, WorkflowID: updated.InstanceID,
		Payload: mustMarshalJSON(payload),
	})
	return updated, nil
}

// commitTypes are the tags that name a commit type.
var commitTypes = map[string]bool{
	"feat": true, "fix": true, "test": true, "docs": true, "chore": true,
	"refactor": true, "perf": true, "ci": true, "build": true,
}

// commitPrefix matches the type of a title in commit form; group 1 is the "!"
// of a breaking change.
var commitPrefix = regexp.MustCompile(`^(?:feat|fix|test|docs|chore|refactor|perf|ci|build|style|revert)(?:\([^()]+\))?(!?):\s+`)

// mergeMethod is how item's pull request gets merged; empty means the forge's
// default.
func mergeMethod(cfg hookConfig, inst *domain.WorkflowInstance, adapterName string, item *domain.WorkItem) string {
	return firstNonEmpty(cfg.MergeMethod, stringField(item.Fields, "merge_method"), instanceConfig(inst, adapterName).MergeMethod)
}

func isSquash(method string) bool { return strings.EqualFold(strings.TrimSpace(method), "squash") }

// squashTitle is the title, without the pull request number, of the only
// commit a squash merge of item leaves. Releases read its type, so it comes
// from the item's one type tag, or else the pull request title has it already.
// It never marks a breaking change.
func squashTitle(item *domain.WorkItem) (string, error) {
	title := publicPRTitle(item)
	prefix := commitPrefix.FindStringSubmatch(title)
	var types []string
	for _, tag := range item.Tags {
		if commitTypes[tag] {
			types = append(types, tag)
		}
	}
	if len(types) == 1 {
		if prefix != nil {
			title = title[len(prefix[0]):]
		}
		return types[0] + ": " + lowerFirst(title), nil
	}
	if prefix != nil && prefix[1] == "" {
		return title, nil
	}
	return "", fmt.Errorf("%w (feat, fix, test, docs, chore, refactor, perf, ci or build). Run `flow items update %s --tag <type>`, then try again", domain.ErrNeedsTypeTag, item.ID)
}

// lowerFirst lowercases the first letter of s, unless it starts an acronym
// such as API.
func lowerFirst(s string) string {
	first, n := utf8.DecodeRuneInString(s)
	if second, _ := utf8.DecodeRuneInString(s[n:]); unicode.IsUpper(second) {
		return s
	}
	return string(unicode.ToLower(first)) + s[n:]
}

// checkSquashTitle refuses to hand item in when its template would squash its
// pull request without a commit type for the title, so that the tag is there
// before the pull request opens.
func checkSquashTitle(tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem) error {
	for _, h := range tmpl.IntegrationHooks {
		if h.Action != "merge_pr" {
			continue
		}
		var cfg hookConfig
		if len(h.Config) > 0 {
			_ = json.Unmarshal(h.Config, &cfg)
		}
		if !isSquash(mergeMethod(cfg, inst, mergeAdapter(h, cfg), item)) {
			continue
		}
		if _, err := squashTitle(item); err != nil {
			return fmt.Errorf("%w: %w. The item has not moved", domain.ErrHandInRefused, err)
		}
	}
	return nil
}

// mergeAdapter is the forge adapter the merge_pr hook h merges through.
func mergeAdapter(h domain.IntegrationHook, cfg hookConfig) string {
	if h.AdapterType != "git-forge" {
		return h.AdapterType
	}
	return firstNonEmpty(cfg.Adapter, "github")
}
