// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ReleaseHookAdapterType is the integration config that makes an instance
// queue an update work item in another instance when a release of its
// repository is ready.
const ReleaseHookAdapterType = "release_hook"

const (
	// releaseHookAttempts is how often creating the work item is tried at most.
	releaseHookAttempts = 3
	// releaseHookDefaultPattern is the tag filter when none is configured.
	releaseHookDefaultPattern = "v*"
	// releaseHookMaxTag bounds the tag kept in titles, fields and notices.
	releaseHookMaxTag = 200
	// releaseHookMaxTool bounds the tool name in notices.
	releaseHookMaxTool = 60
)

// releaseHookDelays are the pauses before the second and third attempt.
var releaseHookDelays = []time.Duration{time.Second, 3 * time.Second}

// releaseHookConfig is the release_hook integration config.
type releaseHookConfig struct {
	Tool           string     `json:"tool"`
	TagPattern     string     `json:"tag_pattern"`
	StripPrefix    string     `json:"strip_prefix"`
	TargetInstance string     `json:"target_instance"`
	NotifyChannel  string     `json:"notify_channel"`
	NotifyMentions handleList `json:"notify_mentions"`
}

// releaseHooks runs release hooks in the background.
type releaseHooks struct {
	delays []time.Duration
	// create replaces the store's CreateWorkItem in tests.
	create func(ctx context.Context, w *domain.WorkItem) error
	wg     sync.WaitGroup
}

func (h *releaseHooks) delay(attempt int) time.Duration {
	delays := releaseHookDelays
	if h.delays != nil {
		delays = h.delays
	}
	if attempt-1 < len(delays) {
		return delays[attempt-1]
	}
	return 0
}

// releaseHookOf returns the instance's release hook config, or false when it
// is missing or invalid: then nothing happens.
func releaseHookOf(inst *domain.WorkflowInstance) (releaseHookConfig, bool) {
	var raw json.RawMessage
	for _, ic := range inst.IntegrationConfigs {
		if strings.EqualFold(ic.AdapterType, ReleaseHookAdapterType) && len(ic.Config) > 0 {
			raw = ic.Config
			break
		}
	}
	if raw == nil {
		return releaseHookConfig{}, false
	}
	var cfg releaseHookConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		log.Warn("release hook skipped: its config is not valid JSON", "instance", inst.ID)
		return releaseHookConfig{}, false
	}
	cfg.Tool, cfg.TargetInstance = strings.TrimSpace(cfg.Tool), strings.TrimSpace(cfg.TargetInstance)
	cfg.NotifyChannel = strings.TrimPrefix(strings.TrimSpace(cfg.NotifyChannel), "#")
	cfg.TagPattern = cmp.Or(strings.TrimSpace(cfg.TagPattern), releaseHookDefaultPattern)
	if cfg.Tool == "" || cfg.TargetInstance == "" {
		log.Warn("release hook skipped: tool and target_instance are required", "instance", inst.ID)
		return releaseHookConfig{}, false
	}
	if _, err := path.Match(cfg.TagPattern, ""); err != nil {
		log.Warn("release hook skipped: tag_pattern is not a valid pattern", "instance", inst.ID, "tag_pattern", cfg.TagPattern)
		return releaseHookConfig{}, false
	}
	return cfg, true
}

// releaseHookTags filters a release tag: it returns the tag to install (with
// strip_prefix removed) and false when the tag does not match tag_pattern.
func releaseHookTags(cfg releaseHookConfig, raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if ok, err := path.Match(cfg.TagPattern, raw); err != nil || !ok {
		return "", false
	}
	tag := strings.TrimPrefix(raw, cfg.StripPrefix)
	if tag == "" {
		return "", false
	}
	return tag, true
}

// releaseHookItemID derives the update item's ID from the event, so a retry
// after a crash finds the item it already created.
func releaseHookItemID(sourceInstance, eventID string) string {
	sum := sha256.Sum256([]byte("release-hook\n" + sourceInstance + "\n" + eventID))
	return "wi_" + hex.EncodeToString(sum[:6])
}

// releaseHookJob is one claimed release hook run.
type releaseHookJob struct {
	cfg      releaseHookConfig
	delivery *domain.ReleaseHookDelivery
	repo     string
	tag      string // tag with strip_prefix removed
	rawTag   string
	commit   string
	url      string
}

// startReleaseHook claims a ready release and returns the function that
// queues the update item in the background; call it once the event is
// recorded. It returns nil when the instance has no valid hook, the tag does
// not match, or the event was already claimed, so a replay or a second reader
// never queues a second item. An error means the claim could not be recorded;
// the event must then be retried.
func (s *Service) startReleaseHook(ctx context.Context, inst *domain.WorkflowInstance, repo string, ev *domain.UpstreamEvent) (func(), error) {
	cfg, ok := releaseHookOf(inst)
	if !ok {
		return nil, nil
	}
	tag, ok := releaseHookTags(cfg, ev.Tag)
	if !ok {
		log.Info("release hook skipped: tag does not match tag_pattern", "instance", inst.ID, "tag", ev.Tag, "tag_pattern", cfg.TagPattern)
		return nil, nil
	}
	job := &releaseHookJob{
		cfg: cfg, repo: repo, tag: cleanText(tag, releaseHookMaxTag), rawTag: cleanText(ev.Tag, releaseHookMaxTag),
		commit: ev.CommitSHA, url: safeURL(ev.URL, ""),
		delivery: &domain.ReleaseHookDelivery{InstanceID: inst.ID, EventID: ev.ID, Tool: cfg.Tool, Tag: cleanText(tag, releaseHookMaxTag)},
	}
	claimed, err := s.store.ClaimReleaseHookDelivery(ctx, job.delivery)
	if err != nil || !claimed {
		return nil, err
	}
	bg := context.WithoutCancel(ctx)
	return func() {
		s.releaseHooks.wg.Add(1)
		go func() {
			defer s.releaseHooks.wg.Done()
			s.runReleaseHook(bg, inst, job)
		}()
	}, nil
}

// runReleaseHook creates the update item (at most releaseHookAttempts tries),
// records the outcome and posts the mention, or one failure notice to the
// source instance's channel.
func (s *Service) runReleaseHook(ctx context.Context, inst *domain.WorkflowInstance, job *releaseHookJob) {
	d := job.delivery
	var (
		item   *domain.WorkItem
		target *domain.WorkflowInstance
		reason string
	)
	for attempt := 1; attempt <= releaseHookAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
			case <-time.After(s.releaseHooks.delay(attempt - 1)):
			}
		}
		d.Attempts = attempt
		var err error
		var retry bool
		item, target, reason, retry, err = s.queueReleaseUpdate(ctx, inst, job)
		if err == nil {
			break
		}
		log.Warn("release hook: could not queue the update item", "instance", inst.ID, "event", d.EventID,
			"tool", d.Tool, "tag", d.Tag, "target", job.cfg.TargetInstance, "attempt", attempt, "err", err)
		if !retry {
			break
		}
	}

	payload := map[string]any{"event_id": d.EventID, "tool": d.Tool, "tag": d.Tag, "attempts": d.Attempts,
		"target_instance": job.cfg.TargetInstance}
	if item != nil {
		d.Status, d.Error = domain.ReleaseHookQueued, ""
		payload["work_item_id"] = item.ID
		log.Info("release hook queued an update", "instance", inst.ID, "event", d.EventID, "tool", d.Tool, "tag", d.Tag, "work_item", item.ID)
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventReleaseHookQueued, AgentID: githubEventsActor, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload)})
	} else {
		d.Status, d.Error = domain.ReleaseHookFailed, reason
		payload["error"] = reason
		log.Error("release hook failed", "instance", inst.ID, "event", d.EventID, "tool", d.Tool, "tag", d.Tag, "err", reason)
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventReleaseHookFailed, AgentID: githubEventsActor, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload)})
	}
	if err := s.store.FinishReleaseHookDelivery(ctx, d); err != nil {
		log.Error("release hook: could not record the outcome", "instance", inst.ID, "event", d.EventID, "err", err)
	}
	if item != nil {
		s.postReleaseHookQueued(ctx, target, job, item)
	} else {
		s.postReleaseHookFailure(ctx, inst, d, reason)
	}
}

// queueReleaseUpdate makes one attempt at creating the update item in the
// target instance. On failure it returns a short reason for the notice and
// whether another attempt may help.
func (s *Service) queueReleaseUpdate(ctx context.Context, inst *domain.WorkflowInstance, job *releaseHookJob) (item *domain.WorkItem, target *domain.WorkflowInstance, reason string, retry bool, err error) {
	id := releaseHookItemID(inst.ID, job.delivery.EventID)
	target, err = s.store.GetInstance(ctx, job.cfg.TargetInstance)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil, "target instance " + mdCode(job.cfg.TargetInstance, 60) + " not found", false, err
	}
	if err != nil {
		return nil, nil, "the target instance could not be read", true, err
	}
	// An earlier attempt may have created the item before failing.
	if existing, gerr := s.store.GetWorkItem(ctx, id); gerr == nil {
		return existing, target, "", false, nil
	}
	tmpl, err := s.store.GetTemplate(ctx, target.TemplateID)
	if err != nil {
		return nil, nil, "the target instance's template could not be read", true, err
	}
	if len(tmpl.Steps) == 0 {
		return nil, nil, "the target instance's template has no steps", false, fmt.Errorf("template %s has no steps", tmpl.ID)
	}
	first := slices.MinFunc(tmpl.Steps, func(a, b domain.Step) int { return cmp.Compare(a.Position, b.Position) })
	item = &domain.WorkItem{
		ID: id, InstanceID: target.ID, CurrentStepID: first.ID, Priority: domain.PriorityNormal,
		Title: fmt.Sprintf("Update %s to %s", job.cfg.Tool, job.tag),
		Fields: mustMarshalJSON(map[string]string{
			"tool": job.cfg.Tool, "repo": job.repo, "tag": job.tag, "source_tag": job.rawTag,
			"commit": job.commit, "release_url": job.url, "event_id": job.delivery.EventID,
			"source_instance": inst.ID,
		}),
	}
	create := s.store.CreateWorkItem
	if s.releaseHooks.create != nil {
		create = s.releaseHooks.create
	}
	if err := create(ctx, item); err != nil {
		if errors.Is(err, domain.ErrAlreadyExists) {
			if existing, gerr := s.store.GetWorkItem(ctx, id); gerr == nil {
				return existing, target, "", false, nil
			}
		}
		return nil, nil, "the work item could not be saved", true, err
	}
	return item, target, "", false, nil
}

// postReleaseHookQueued mentions notify_mentions in notify_channel about the
// new item. When it fails the item still counts as queued.
func (s *Service) postReleaseHookQueued(ctx context.Context, target *domain.WorkflowInstance, job *releaseHookJob, item *domain.WorkItem) {
	if s.chat == nil {
		return
	}
	channel := job.cfg.NotifyChannel
	if channel == "" {
		cfg, _ := runtimeConfig(target)
		channel = s.workerNotifyChannel(ctx, target, cfg, &domain.WorkItem{})
	}
	if channel == "" {
		log.Info("release hook: no channel for the update notice", "work_item", item.ID)
		return
	}
	mentions := []string(job.cfg.NotifyMentions)
	if mentions == nil {
		mentions = notifyMentions(target, nil)
	}
	text := fmt.Sprintf("📦 %s %s is released. Queued %s to update it.",
		mdCode(job.cfg.Tool, releaseHookMaxTool), mdCode(job.tag, releaseHookMaxTag), item.ID)
	if _, err := s.postNotice(ctx, target, domain.ChatNotice{
		Channel: channel, Content: text, Mentions: mentions,
		IdempotencyKey: noticeKey("release-hook:"+job.delivery.InstanceID+":"+job.delivery.EventID, channel),
	}, map[string]any{"work_item_id": item.ID, "event_id": job.delivery.EventID}); err != nil {
		log.Warn("release hook: update notice not posted; the item is queued", "work_item", item.ID, "channel", channel, "err", err)
	}
}

// postReleaseHookFailure posts the failure notice to the instance's channel.
func (s *Service) postReleaseHookFailure(ctx context.Context, inst *domain.WorkflowInstance, d *domain.ReleaseHookDelivery, reason string) {
	if s.chat == nil {
		return
	}
	n := &githubNotice{
		key:  "release-hook-failed:" + d.EventID,
		wake: true,
		text: fmt.Sprintf("⚠️ Couldn't queue the %s %s update: %s.", mdCode(d.Tool, releaseHookMaxTool), mdCode(d.Tag, releaseHookMaxTag), reason),
	}
	for _, t := range s.noticeTargets(ctx, inst, n) {
		if _, err := s.postNotice(ctx, inst, domain.ChatNotice{
			Channel: t.Channel, Content: n.text, Mentions: t.Mentions, IdempotencyKey: noticeKey(n.key, t.Channel),
		}, map[string]any{"event_id": d.EventID}); err != nil {
			log.Error("release hook failure notice not posted", "instance", inst.ID, "channel", t.Channel, "event", d.EventID, "err", err)
		}
	}
}
