// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const (
	flowCallbackBase = "http://flow.example"
	flowCallback     = flowCallbackBase + "/v1/webhooks/sharkfin"
)

// answerProto posts Sharkfin's a2ui.responded as a webhook of format proto
// sends it.
func answerProto(t *testing.T, sf *harness.Client, question, reply int64, responder string, choices []string, source string) {
	t.Helper()
	payload := map[string]any{
		"type": "a2ui.responded", "timestamp": "2026-12-23T10:00:00Z",
		"data": map[string]any{
			"meta":    map[string]any{"source": "sharkfin"},
			"channel": "show", "channel_uuid": "00000000-0000-4000-8000-000000000001", "channel_type": "channel", "channel_public": true,
			"message_id": strconv.FormatInt(question, 10), "seq": "1",
			"reply_message_id": strconv.FormatInt(reply, 10), "reply_seq": "2",
			"responder": map[string]any{"id": "id-" + responder, "username": responder, "kind": "user"},
			"choices":   choices, "responded_at": "2026-12-23T10:00:00Z", "source": source,
		},
	}
	if status, body, err := sf.PostJSON("/v1/webhooks/sharkfin", payload, nil); err != nil || status != http.StatusNoContent {
		t.Fatalf("webhook: status=%d err=%v body=%s", status, err, body)
	}
}

// Flow registers its webhook as proto, and an answer in that format resolves
// the card. The echo of Flow's own resolutions (source "flow") does not.
func TestSharkfinWebhookFormat_ProtoAnswerResolvesCard(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--webhook-base-url", flowCallbackBase))
	defer env.Cleanup(t)
	want := []harness.SharkfinWebhook{{ID: "wh-1", URL: flowCallback, Format: "proto"}}
	eventually(t, "the proto webhook", func() bool { return slices.Equal(env.Sharkfin.Webhooks(), want) })

	lead := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user"))
	sf := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-sharkfin", "sharkfin", "Sharkfin", "service"))
	wi := submitToReview(t, lead, seedReviewGate(t, lead, "show", nil), nil)
	var card gateCardVM
	if status, body, err := lead.PostJSON("/v1/items/"+wi+"/gate-card", map[string]any{
		"question": "Publish the episode?", "for": []string{"kaz"},
		"options": []map[string]any{
			{"label": "Publish now", "action": "approve", "transition_id": "publish"},
			{"label": "Rework", "action": "reject"},
		},
	}, &card); err != nil || status != http.StatusCreated {
		t.Fatalf("create gate card: status=%d err=%v body=%s", status, err, body)
	}

	answerProto(t, sf, card.QuestionMessageID, 701, "kaz", []string{"A"}, "flow")
	if step := itemStep(t, lead, wi); step != "stp_review" {
		t.Fatalf("Flow's own echo moved the item to %s", step)
	}
	answerProto(t, sf, card.QuestionMessageID, 702, "kaz", []string{"A"}, "web")
	if step := itemStep(t, lead, wi); step != "stp_published" {
		t.Fatalf("item at %s, want stp_published", step)
	}
	if cards := gateCards(t, lead, wi); len(cards) != 1 || cards[0].Status != "resolved" || cards[0].ResolvedBy != "kaz" {
		t.Fatalf("cards = %+v", cards)
	}
}

// A kept legacy webhook is switched in place; a Sharkfin that doesn't know
// the format leaves Flow with a working legacy webhook.
func TestSharkfinWebhookFormat_KeptAndOldSharkfin(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--webhook-base-url", flowCallbackBase))
	defer env.Cleanup(t)
	has := func(id, format string) func() bool {
		return func() bool {
			return slices.Equal(env.Sharkfin.Webhooks(), []harness.SharkfinWebhook{{ID: id, URL: flowCallback, Format: format}})
		}
	}
	eventually(t, "the first webhook", has("wh-1", "proto"))

	legacy := harness.SharkfinWebhook{ID: "wh-kept", URL: flowCallback, Format: "legacy"}
	env.Sharkfin.SetWebhooks(legacy)
	env.Daemon.Restart(t)
	eventually(t, "the kept webhook in proto", has("wh-kept", "proto"))

	env.Sharkfin.SetOldWebhooks(true)
	env.Sharkfin.SetWebhooks(legacy)
	env.Daemon.Restart(t)
	eventually(t, "the warning about the kept webhook", func() bool {
		return strings.Contains(env.Daemon.LogText(), "sharkfin webhook stays in the legacy format")
	})
	if !has("wh-kept", "legacy")() {
		t.Fatalf("webhooks = %+v", env.Sharkfin.Webhooks())
	}

	env.Sharkfin.SetWebhooks()
	env.Daemon.Restart(t)
	eventually(t, "a webhook without format", has("wh-1", "legacy"))
}
