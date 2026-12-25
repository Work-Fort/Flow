// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// handleList is a list of chat handles. It decodes from a JSON array or a
// single string and is normalized: trimmed, without a leading "@", without
// duplicates or empty entries. Anything else decodes as an empty list, so a
// typo cannot invalidate the config around it. "all" is dropped: the chat
// service rejects it in an explicit mention list.
type handleList []string

func (h *handleList) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*h = toHandles(v)
	return nil
}

func toHandles(v any) handleList {
	var raw []any
	switch x := v.(type) {
	case string:
		raw = []any{x}
	case []any:
		raw = x
	}
	out := handleList{}
	for _, e := range raw {
		s, _ := e.(string)
		s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "@"))
		if s == "" || strings.EqualFold(s, "all") || slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, s) }) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// notifyMentions returns the handles to ping for an instance: the item's
// notify_mentions field when present (an empty list pings nobody), otherwise
// the runtime config notify_mentions.
func notifyMentions(inst *domain.WorkflowInstance, item *domain.WorkItem) []string {
	if item != nil {
		if v, ok := decodeFieldsMap(item.Fields)["notify_mentions"]; ok && v != nil {
			return toHandles(v)
		}
	}
	cfg, _ := runtimeConfig(inst)
	return cfg.NotifyMentions
}

// mentionPrefix renders handles for the start of a message. The ping itself
// comes from ChatNotice.Mentions.
func mentionPrefix(handles []string) string {
	var b strings.Builder
	for _, h := range handles {
		b.WriteString("@" + h + " ")
	}
	return b.String()
}

// postNotice delivers a status notice: n.Mentions are the configured handles,
// which it filters with noticeTags. ref identifies the cause in the audit log;
// its work_item_id names the item the notice is about.
func (s *Service) postNotice(ctx context.Context, inst *domain.WorkflowInstance, n domain.ChatNotice, ref map[string]any) (*domain.ChatNoticeResult, error) {
	var item *domain.WorkItem
	if id, _ := ref["work_item_id"].(string); id != "" {
		var err error
		if item, err = s.store.GetWorkItem(ctx, id); err != nil {
			log.Warn("chat notice: work item not read; not tagging its requester or assignee", "work_item", id, "err", err)
		}
	}
	n.Mentions = s.noticeTags(ctx, domain.NoticeStatus, item, n.Mentions)
	return s.sendNotice(ctx, inst, n, ref)
}

// sendNotice delivers n, prefixed with its mentions, and records handles the
// chat service could not resolve. ref identifies the cause in the audit log.
func (s *Service) sendNotice(ctx context.Context, inst *domain.WorkflowInstance, n domain.ChatNotice, ref map[string]any) (*domain.ChatNoticeResult, error) {
	n.Content = mentionPrefix(n.Mentions) + n.Content
	ctx, cancel := context.WithTimeout(ctx, workerNoticeTimeout)
	defer cancel()
	res, err := s.chat.PostNotice(ctx, n)
	if err != nil {
		return nil, err
	}
	if len(res.UnresolvedMentions) > 0 {
		log.Warn("chat notice delivered, but some mentions are unknown: nobody was pinged for them",
			"channel", n.Channel, "unresolved", res.UnresolvedMentions)
		payload := map[string]any{"channel": n.Channel, "mentions": n.Mentions, "unresolved_mentions": res.UnresolvedMentions}
		for k, v := range ref {
			payload[k] = v
		}
		e := domain.AuditEvent{Type: domain.AuditEventChatMentionUnresolved, Payload: mustMarshalJSON(payload)}
		if inst != nil {
			e.WorkflowID = inst.ID
		}
		s.recordAudit(ctx, inst, e)
	}
	return res, nil
}
