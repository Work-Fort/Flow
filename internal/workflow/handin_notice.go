// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// handInRetryDelays are the waits between attempts to post a hand-in notice,
// so there is one attempt more than there are delays.
var handInRetryDelays = []time.Duration{time.Second, 3 * time.Second}

// handInNotices tracks the hand-in notices being posted in the background.
type handInNotices struct {
	retryDelays []time.Duration
	wg          sync.WaitGroup
}

// announceHandIn tells the project channel that item is ready for review,
// pinging the configured handles and the people who asked for it (noticeTags).
// h is the committed hand-in, whoever made it. It posts in the background: chat
// can neither delay nor fail the transition.
func (s *Service) announceHandIn(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, h *domain.TransitionHistory) {
	if s.chat == nil {
		log.Info("hand-in notice not posted (no chat provider)", "work_item", item.ID)
		return
	}
	ctx = context.WithoutCancel(ctx)
	snapshot := *item // later hooks of this transition change the item
	s.handIns.wg.Add(1)
	go func() {
		defer s.handIns.wg.Done()
		s.postHandIn(ctx, inst, &snapshot, h)
	}()
}

func (s *Service) postHandIn(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, h *domain.TransitionHistory) {
	cfg, _ := runtimeConfig(inst)
	channel := s.workerNotifyChannel(ctx, inst, cfg, item)
	if channel == "" {
		log.Warn("hand-in notice not posted: no channel resolves for the work item", "work_item", item.ID)
		return
	}
	text := fmt.Sprintf("📥 %s is ready for review.", itemLabel(item))
	if branch := cleanText(trimBranch(stringField(item.Fields, "combine_branch")), 200); branch != "" {
		text += fmt.Sprintf(" Branch: %s.", branch)
	}
	if flag := reviewFlagSummary(item); flag != "" {
		text += "\n⚠ " + flag
	}
	if h.Report != "" {
		text += "\n\n" + reportExcerpt(h.Report, item.ID)
	}
	// The key is per hand-in: a retry whose first post did arrive is dropped,
	// while handing in again after rework is announced again.
	notice := domain.ChatNotice{
		Channel: channel, Content: text, Mentions: s.noticeTags(ctx, domain.NoticeReviews, item, notifyMentions(inst, item)),
		IdempotencyKey: noticeKey("hand-in:"+h.ID, channel),
	}

	var err error
	attempts := len(s.handIns.retryDelays) + 1
	for i := range attempts {
		if i > 0 {
			time.Sleep(s.handIns.retryDelays[i-1])
		}
		if _, err = s.sendNotice(ctx, inst, notice, map[string]any{"work_item_id": item.ID}); err == nil {
			return
		}
	}
	log.Warn("hand-in notice failed; nobody was told the item is ready for review",
		"work_item", item.ID, "channel", channel, "attempts", attempts, "err", err)
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type:       domain.AuditEventHandInNoticeFailed,
		AgentID:    h.TriggeredBy,
		WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{
			"work_item_id":          item.ID,
			"transition_id":         h.TransitionID,
			"transition_history_id": h.ID,
			"channel":               channel,
			"mentions":              notice.Mentions,
			"attempts":              attempts,
			"error":                 truncate(err.Error(), 400),
		}),
	})
}

// handInReportChars is about how much of a hand-in report the chat notice
// shows; the full report stays on the item's history.
const handInReportChars = 3000

// reportExcerpt is report (already redacted) cut to about handInReportChars
// characters, at a line end where one is near, pointing to the full report on
// item itemID when cut.
func reportExcerpt(report, itemID string) string {
	report = strings.TrimSpace(report)
	runes := []rune(report)
	if len(runes) <= handInReportChars {
		return report
	}
	cut := string(runes[:handInReportChars])
	if i := strings.LastIndexByte(cut, '\n'); i > len(cut)*4/5 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " \t\n") + "\n\n… (full report on the item: " + itemID + ")"
}
