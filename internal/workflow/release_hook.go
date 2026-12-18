// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ReleaseHookAdapterType is the integration config that makes an instance
// queue an update work item in another instance when a release of its
// repository is ready. Flow converts it on read into a built-in rule preset
// (releaseHookPreset) that the rules engine runs; the config itself is kept
// as is, so existing instances need no changes.
const ReleaseHookAdapterType = "release_hook"

const (
	// releaseHookDefaultPattern is the tag filter when none is configured.
	releaseHookDefaultPattern = "v*"
)

// releaseHookConfig is the release_hook integration config.
type releaseHookConfig struct {
	Tool           string     `json:"tool"`
	TagPattern     string     `json:"tag_pattern"`
	StripPrefix    string     `json:"strip_prefix"`
	TargetInstance string     `json:"target_instance"`
	NotifyChannel  string     `json:"notify_channel"`
	NotifyMentions handleList `json:"notify_mentions"`
}

func releaseHookRaw(inst *domain.WorkflowInstance) json.RawMessage {
	for _, ic := range inst.IntegrationConfigs {
		if strings.EqualFold(ic.AdapterType, ReleaseHookAdapterType) && len(ic.Config) > 0 {
			return ic.Config
		}
	}
	return nil
}

// hasReleaseHook reports whether inst has a release_hook config.
func hasReleaseHook(inst *domain.WorkflowInstance) bool { return releaseHookRaw(inst) != nil }

// releaseHookOf returns the instance's release hook config, or false when it
// is missing or invalid: then nothing happens.
func releaseHookOf(inst *domain.WorkflowInstance) (releaseHookConfig, bool) {
	raw := releaseHookRaw(inst)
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

// releaseHookPreset converts the instance's release_hook config into the
// equivalent rule: on a ready release whose tag matches tag_pattern (with
// strip_prefix removed, it must not be empty), queue "Update <tool> to <tag>"
// in target_instance (by ID or key) and mention notify_mentions in
// notify_channel (both default to the target's). The mention is optional:
// when it fails the item still counts as queued. The preset keeps the item
// IDs the release hook gave, and, as before, doesn't need the target's
// accepts_items_from.
func releaseHookPreset(inst *domain.WorkflowInstance) (domain.InstanceRule, bool) {
	cfg, ok := releaseHookOf(inst)
	if !ok {
		return domain.InstanceRule{}, false
	}
	post := &domain.RulePost{
		Channel:  "{{notify_channel}}",
		Instance: cfg.TargetInstance,
		Text:     "📦 {{tool | code}} {{tag | trimPrefix(strip_prefix) | code}} is released. Queued {{created.id}} to update it.",
	}
	if cfg.NotifyMentions != nil {
		post.Mentions = []string(cfg.NotifyMentions)
		if post.Mentions == nil {
			post.Mentions = []string{}
		}
	}
	return domain.InstanceRule{
		Key:    ReleaseHookAdapterType,
		Preset: ReleaseHookAdapterType,
		On:     domain.TriggerReleaseReady,
		When:   `repo != "" && tag != "" && tag.glob(tag_pattern) && tag != strip_prefix && !event.backfill`,
		Vars: map[string]string{
			"tool": cfg.Tool, "tag_pattern": cfg.TagPattern, "strip_prefix": cfg.StripPrefix,
			"target_instance": cfg.TargetInstance, "notify_channel": cfg.NotifyChannel,
		},
		Do: []domain.RuleAction{
			{CreateItem: &domain.RuleCreateItem{
				Instance: cfg.TargetInstance,
				Title:    "Update {{tool}} to {{tag | trimPrefix(strip_prefix)}}",
				Fields: map[string]string{
					"tool": "{{tool}}", "repo": "{{repo}}", "tag": "{{tag | trimPrefix(strip_prefix)}}", "source_tag": "{{tag}}",
					"commit": "{{commit_sha}}", "release_url": "{{url}}", "event_id": "{{event.id}}",
					"source_instance": "{{instance.id}}",
				},
			}},
			{Post: post, Optional: true},
		},
		FailureNotice: "⚠️ Couldn't queue the {{tool | code}} {{tag | trimPrefix(strip_prefix) | code}} update: {{error}}.",
	}, true
}

// releaseHookItemID derives the update item's ID from the event, so a retry
// after a crash finds the item it already created.
func releaseHookItemID(sourceInstance, eventID string) string {
	sum := sha256.Sum256([]byte("release-hook\n" + sourceInstance + "\n" + eventID))
	return "wi_" + hex.EncodeToString(sum[:6])
}
