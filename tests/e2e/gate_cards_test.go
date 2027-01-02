// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// notAgentsGuard keeps the project's agents out of the review gate, as
// ShowRunner's stp_sv_kaz_review does.
const notAgentsGuard = `!(actor.agent_id in ["show-lead", "show-dev"])`

type gateCardVM struct {
	ID                string   `json:"id"`
	WorkItemID        string   `json:"work_item_id"`
	StepID            string   `json:"step_id"`
	Channel           string   `json:"channel"`
	QuestionMessageID int64    `json:"question_message_id"`
	QuestionSeq       int64    `json:"question_seq"`
	AllowOther        bool     `json:"allow_other"`
	OtherAction       string   `json:"other_action"`
	AllowedResponders []string `json:"allowed_responders"`
	Status            string   `json:"status"`
	ResolvedBy        string   `json:"resolved_by"`
	Options           []struct {
		ID           string `json:"id"`
		Action       string `json:"action"`
		TransitionID string `json:"transition_id"`
		AttachmentID string `json:"attachment_id"`
	} `json:"options"`
}

// seedReviewGate creates a template with a human-only review gate:
// draft --submit--> review --publish--> published, --schedule--> scheduled,
// and the rejection branch --rework--> draft, all guarded by
// notAgentsGuard. It returns an instance with the given rules.
func seedReviewGate(t *testing.T, c *harness.Client, key string, rules []any) string {
	t.Helper()
	var tpl struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/templates", map[string]any{"name": "Show " + key}, &tpl); err != nil || status != http.StatusCreated {
		t.Fatalf("create template: status=%d err=%v body=%s", status, err, body)
	}
	patch := map[string]any{
		"steps": []map[string]any{
			{"id": "stp_draft", "key": "draft", "name": "Draft", "type": "task", "position": 0},
			{"id": "stp_review", "key": "review", "name": "Kaz review", "type": "gate", "position": 1,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "", "rejection_step_id": "stp_draft"}},
			{"id": "stp_published", "key": "published", "name": "Published", "type": "task", "position": 2},
			{"id": "stp_scheduled", "key": "scheduled", "name": "Scheduled", "type": "task", "position": 3},
		},
		"transitions": []map[string]any{
			{"id": "trn_submit", "key": "submit", "name": "Submit", "from_step_id": "stp_draft", "to_step_id": "stp_review"},
			{"id": "trn_publish", "key": "publish", "name": "Publish", "from_step_id": "stp_review", "to_step_id": "stp_published", "guard": notAgentsGuard},
			{"id": "trn_schedule", "key": "schedule", "name": "Schedule", "from_step_id": "stp_review", "to_step_id": "stp_scheduled", "guard": notAgentsGuard},
			{"id": "trn_rework", "key": "rework", "name": "Rework", "from_step_id": "stp_review", "to_step_id": "stp_draft", "guard": notAgentsGuard},
		},
	}
	if status, body, err := c.PatchJSON("/v1/templates/"+tpl.ID, patch, nil); err != nil || status != http.StatusOK {
		t.Fatalf("seed template: status=%d err=%v body=%s", status, err, body)
	}
	var inst struct {
		ID string `json:"id"`
	}
	body := map[string]any{
		"template_id": tpl.ID, "team_id": "team-show", "name": key, "key": key,
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"notify_channel": "show"}}},
	}
	if rules != nil {
		body["rules"] = rules
	}
	if status, raw, err := c.PostJSON("/v1/instances", body, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d err=%v body=%s", status, err, raw)
	}
	return inst.ID
}

// submitToReview creates an item and moves it to the review gate.
func submitToReview(t *testing.T, c *harness.Client, instID string, fields map[string]any) string {
	t.Helper()
	var wi struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances/"+instID+"/items", map[string]any{"title": "Episode", "fields": fields}, &wi); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d err=%v body=%s", status, err, body)
	}
	if status, body, err := c.PostJSON("/v1/items/"+wi.ID+"/transition", map[string]any{"transition_id": "trn_submit", "actor_agent_id": "show-dev"}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("submit: status=%d err=%v body=%s", status, err, body)
	}
	return wi.ID
}

func itemStep(t *testing.T, c *harness.Client, id string) string {
	t.Helper()
	var wi struct {
		CurrentStepID string `json:"current_step_id"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+id, &wi); err != nil || status != http.StatusOK {
		t.Fatalf("get item: status=%d err=%v body=%s", status, err, body)
	}
	return wi.CurrentStepID
}

type approvalVM struct {
	AgentID  string `json:"agent_id"`
	Decision string `json:"decision"`
	Comment  string `json:"comment"`
}

func itemApprovals(t *testing.T, c *harness.Client, id string) []approvalVM {
	t.Helper()
	var out []approvalVM
	if status, body, err := c.GetJSON("/v1/items/"+id+"/approvals", &out); err != nil || status != http.StatusOK {
		t.Fatalf("approvals: status=%d err=%v body=%s", status, err, body)
	}
	return out
}

func gateCards(t *testing.T, c *harness.Client, id string) []gateCardVM {
	t.Helper()
	var out []gateCardVM
	if status, body, err := c.GetJSON("/v1/items/"+id+"/gate-cards", &out); err != nil || status != http.StatusOK {
		t.Fatalf("gate cards: status=%d err=%v body=%s", status, err, body)
	}
	return out
}

// answer posts Sharkfin's a2ui.responded webhook for a question.
func answer(t *testing.T, sf *harness.Client, question, reply int64, responder string, selected []string, other string) {
	t.Helper()
	if selected == nil {
		selected = []string{}
	}
	payload := map[string]any{
		"event": "a2ui.responded", "channel_id": 7, "channel_uuid": "00000000-0000-4000-8000-000000000001",
		"channel_name": "show", "channel_type": "public", "question_message_id": question, "question_seq": 1,
		"reply_message_id": reply, "reply_seq": reply, "responder": responder, "responder_type": "user",
		"selected_ids": selected, "responded_at": "2026-12-18T10:00:00Z",
	}
	if other != "" {
		payload["other_text"] = other
	}
	if status, body, err := sf.PostJSON("/v1/webhooks/sharkfin", payload, nil); err != nil || status != http.StatusNoContent {
		t.Fatalf("webhook: status=%d err=%v body=%s", status, err, body)
	}
}

func TestGateCards_AnswerFromSharkfin(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	lead := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user"))
	sf := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-sharkfin", "sharkfin", "Sharkfin", "service"))
	instID := seedReviewGate(t, lead, "show", nil)
	wi := submitToReview(t, lead, instID, nil)

	// The agent can't approve its own gate, neither directly ...
	if status, body, err := lead.PostJSON("/v1/items/"+wi+"/approve", map[string]any{"agent_id": "kaz"}, nil); err != nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("agent approve: status=%d err=%v body=%s", status, err, body)
	}
	if status, body, err := lead.PostJSON("/v1/items/"+wi+"/reject", map[string]any{"comment": "nah"}, nil); err != nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("agent reject: status=%d err=%v body=%s", status, err, body)
	}

	// ... but it can ask Kaz with a card, showing a cut it uploaded.
	env.Sharkfin.SeedAttachment("att_lead_cut", "cut.mp4", "video/mp4", []byte("cut-bytes"))
	env.Sharkfin.AllowAttachment("att_lead_cut", env.JWKS.Issuer(), "usr-lead")
	var card gateCardVM
	status, body, err := lead.PostJSON("/v1/items/"+wi+"/gate-card", map[string]any{
		"question": "Publish the episode?", "for": []string{"kaz"},
		"options": []map[string]any{
			{"label": "Publish now", "action": "approve", "transition_id": "publish", "attachment_id": "att_lead_cut"},
			{"label": "Schedule", "action": "approve", "transition_id": "trn_schedule"},
			{"label": "Rework", "action": "reject"},
		},
	}, &card)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create gate card: status=%d err=%v body=%s", status, err, body)
	}
	qs := env.Sharkfin.Questions()
	if len(qs) != 1 || card.QuestionMessageID != qs[0].ID || card.Channel != "show" || qs[0].Channel != "show" ||
		!slices.Equal(qs[0].For, []string{"kaz"}) || len(qs[0].Options) != 3 || card.Options[0].TransitionID != "trn_publish" {
		t.Fatalf("card = %+v, questions = %+v", card, qs)
	}
	// The answer will mention the agent that asked, not Flow.
	if got := qs[0].Body["reply_to"]; !reflect.DeepEqual(got, []any{"show-lead"}) {
		t.Fatalf("reply_to = %v, want show-lead", got)
	}
	ups := env.Sharkfin.Uploads()
	if len(ups) != 1 || string(ups[0].Body) != "cut-bytes" || ups[0].Filename != "cut.mp4" || qs[0].Options[0].Media != ups[0].ID {
		t.Fatalf("attachment not copied: uploads = %+v, question = %+v", ups, qs[0])
	}

	// Not someone the card is for, then an agent naming itself: refused.
	answer(t, sf, card.QuestionMessageID, 501, "mallory", []string{"A"}, "")
	answer(t, sf, card.QuestionMessageID, 502, "show-lead", []string{"B"}, "")
	if step := itemStep(t, lead, wi); step != "stp_review" || len(itemApprovals(t, lead, wi)) != 0 {
		t.Fatalf("refused answers acted: step %s", step)
	}

	// Kaz picks Schedule.
	answer(t, sf, card.QuestionMessageID, 503, "kaz", []string{"B"}, "")
	if step := itemStep(t, lead, wi); step != "stp_scheduled" {
		t.Fatalf("item at %s, want stp_scheduled", step)
	}
	// Sharkfin delivering the answer again changes nothing.
	answer(t, sf, card.QuestionMessageID, 503, "kaz", []string{"B"}, "")
	if a := itemApprovals(t, lead, wi); len(a) != 1 || a[0].AgentID != "kaz" || a[0].Decision != "approved" {
		t.Fatalf("approvals = %+v", a)
	}
	cards := gateCards(t, lead, wi)
	if len(cards) != 1 || cards[0].Status != "resolved" || cards[0].ResolvedBy != "kaz" {
		t.Fatalf("cards = %+v", cards)
	}

	var audit struct {
		Events []struct {
			Type    string `json:"type"`
			AgentID string `json:"agent_id"`
		} `json:"events"`
	}
	if status, body, err := lead.GetJSON("/v1/audit/_diag/by-workflow/"+instID, &audit); err != nil || status != http.StatusOK {
		t.Fatalf("audit: status=%d err=%v body=%s", status, err, body)
	}
	var got []string
	for _, e := range audit.Events {
		got = append(got, e.Type+":"+e.AgentID)
	}
	for _, want := range []string{"gate_card_posted:show-lead", "gate_card_denied:mallory", "gate_card_denied:show-lead", "gate_card_resolved:kaz"} {
		if !slices.Contains(got, want) {
			t.Errorf("audit lacks %s: %v", want, got)
		}
	}
}

func TestGateCards_FreeTextRejectsAndStaleAnswers(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user"))
	sf := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-sharkfin", "sharkfin", "Sharkfin", "service"))
	instID := seedReviewGate(t, c, "show", nil)

	// Approve, or free text that rejects with notes.
	wi := submitToReview(t, c, instID, nil)
	var card gateCardVM
	if status, body, err := c.PostJSON("/v1/items/"+wi+"/gate-card", map[string]any{"allow_other": true}, &card); err != nil || status != http.StatusCreated {
		t.Fatalf("create gate card: status=%d err=%v body=%s", status, err, body)
	}
	if !card.AllowOther || card.OtherAction != "reject" || len(card.Options) != 1 || card.Options[0].Action != "approve" {
		t.Fatalf("free-text card = %+v", card)
	}
	answer(t, sf, card.QuestionMessageID, 601, "kaz", nil, "Tighten the cold open.")
	if step := itemStep(t, c, wi); step != "stp_draft" {
		t.Fatalf("item at %s, want stp_draft", step)
	}
	if a := itemApprovals(t, c, wi); len(a) != 1 || a[0].Decision != "rejected" || a[0].Comment != "Tighten the cold open." {
		t.Fatalf("approvals = %+v", a)
	}

	// A card whose item was decided elsewhere is stale; a newer card
	// supersedes an older one.
	wi2 := submitToReview(t, c, instID, nil)
	var old, newer gateCardVM
	for _, out := range []*gateCardVM{&old, &newer} {
		if status, body, err := c.PostJSON("/v1/items/"+wi2+"/gate-card", map[string]any{}, out); err != nil || status != http.StatusCreated {
			t.Fatalf("create gate card: status=%d err=%v body=%s", status, err, body)
		}
	}
	// The older card is withdrawn in Sharkfin too, without a reply there.
	res := env.Sharkfin.Resolutions()
	if len(res) != 1 || res[0].Channel != "show" || res[0].Seq != strconv.FormatInt(old.QuestionSeq, 10) || !res[0].Silent || !res[0].Withdrawn ||
		res[0].Source != "flow" || res[0].ResolvedBy != "kaz" || res[0].Summary != "Superseded by #show#"+strconv.FormatInt(newer.QuestionSeq, 10) {
		t.Fatalf("resolutions after superseding = %+v, old = %+v, newer = %+v", res, old, newer)
	}
	answer(t, sf, old.QuestionMessageID, 701, "kaz", []string{"A"}, "")
	if step := itemStep(t, c, wi2); step != "stp_review" {
		t.Fatalf("superseded card moved the item to %s", step)
	}
	if status, body, err := c.PostJSON("/v1/items/"+wi2+"/approve", map[string]any{}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("approve: status=%d err=%v body=%s", status, err, body)
	}
	answer(t, sf, newer.QuestionMessageID, 702, "kaz", nil, "never mind")
	if step := itemStep(t, c, wi2); step != "stp_published" || len(itemApprovals(t, c, wi2)) != 1 {
		t.Fatalf("stale answer acted: step %s", step)
	}
	// Approving in Flow closed the open card (in Sharkfin too).
	cards := gateCards(t, c, wi2)
	if len(cards) != 2 || cards[0].Status != "resolved" || cards[1].Status != "superseded" {
		t.Fatalf("cards = %+v", cards)
	}
	if res = env.Sharkfin.Resolutions(); len(res) != 2 || res[1].Withdrawn || res[1].Source != "flow" || res[1].Seq != strconv.FormatInt(newer.QuestionSeq, 10) {
		t.Fatalf("resolutions = %+v", res)
	}
	// Answers to questions Flow did not ask are ignored.
	answer(t, sf, 999999, 703, "kaz", []string{"A"}, "")

	// Only items at a gate get cards.
	if status, body, err := c.PostJSON("/v1/items/"+wi2+"/gate-card", map[string]any{}, nil); err != nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("card off a gate: status=%d err=%v body=%s", status, err, body)
	}
}

func TestGateCards_RuleAction(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user"))
	sf := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-sharkfin", "sharkfin", "Sharkfin", "service"))
	rule := map[string]any{
		"key": "ask-kaz", "on": "item.entered_step", "when": `step == "review"`,
		"do": []map[string]any{{"gate_card": map[string]any{
			"question":     "Publish {{item.title}}?",
			"for":          []string{"{{item.fields.reviewer}}"},
			"other_action": "reject", "allow_other": true,
			"options": []map[string]any{{"label": "Publish", "action": "approve", "transition": "publish"}},
		}}},
	}
	instID := seedReviewGate(t, c, "show-rules", []any{rule})
	wi := submitToReview(t, c, instID, map[string]any{"reviewer": "kaz"})

	var cards []gateCardVM
	eventually(t, "gate card", func() bool { cards = gateCards(t, c, wi); return len(cards) == 1 })
	qs := env.Sharkfin.Questions()
	if len(qs) != 1 || qs[0].Question != "Publish Episode?" || !slices.Equal(qs[0].For, []string{"kaz"}) || !qs[0].AllowOther ||
		cards[0].Options[0].TransitionID != "trn_publish" {
		t.Fatalf("question = %+v, card = %+v", qs, cards[0])
	}
	answer(t, sf, cards[0].QuestionMessageID, 801, "kaz", []string{"A"}, "")
	if step := itemStep(t, c, wi); step != "stp_published" {
		t.Fatalf("item at %s, want stp_published", step)
	}
}

// The request has the fields Sharkfin reads: other, and image or media on
// options, whose files are also in attachment_ids.
func TestGateCards_WireBody(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user"))
	wi := submitToReview(t, c, seedReviewGate(t, c, "show", nil), nil)
	env.Sharkfin.SeedAttachment("att_still", "still.png", "image/png", []byte("png"))
	env.Sharkfin.SeedAttachment("att_cut", "cut.mp4", "video/mp4", []byte("mp4"))
	env.Sharkfin.AllowAttachment("att_still", env.JWKS.Issuer(), "usr-lead")
	env.Sharkfin.AllowAttachment("att_cut", env.JWKS.Issuer(), "usr-lead")
	link := "/flow/work-items/" + wi
	var item struct {
		ProjectID string `json:"project_id"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+wi, &item); err != nil || status != http.StatusOK {
		t.Fatalf("get item: status=%d err=%v body=%s", status, err, body)
	}
	if item.ProjectID != "" {
		link += "?project_id=" + item.ProjectID
	}
	card := map[string]any{
		"question": "Which?", "for": []string{"kaz"}, "allow_other": true, "other_action": "reject",
		"options": []map[string]any{
			{"label": "Still", "action": "approve", "transition_id": "trn_publish", "attachment_id": "att_still"},
			{"label": "Cut", "action": "approve", "transition_id": "trn_publish", "attachment_id": "att_cut"},
			{"label": "Neither", "action": "reject"},
		},
	}
	post := func(want int) {
		t.Helper()
		status, raw, err := c.PostJSON("/v1/items/"+wi+"/gate-card", card, nil)
		if err != nil || status != want {
			t.Fatalf("gate card: status=%d err=%v body=%s", status, err, raw)
		}
	}
	check := func(n int, options []any) {
		t.Helper()
		qs, ups := env.Sharkfin.Questions(), env.Sharkfin.Uploads()
		if len(qs) != n || len(ups) != 2*n {
			t.Fatalf("%d questions, %d uploads, want %d and %d", len(qs), len(ups), n, 2*n)
		}
		want := map[string]any{"question": "Which?", "for": []any{"kaz"}, "reply_to": []any{"show-lead"}, "other": true,
			"header": map[string]any{"title": "Episode", "subtitle": "Workflows · show · " + wi, "icon": "workflow", "action_label": "Open", "action_url": link},
			"steps": []any{map[string]any{"label": "Draft", "state": "done"}, map[string]any{"label": "Kaz review", "state": "current"},
				map[string]any{"label": "Published", "state": "upcoming"}},
			"attachment_ids": []any{ups[2*n-2].ID, ups[2*n-1].ID}, "options": options}
		if got := qs[n-1].Body; !reflect.DeepEqual(got, want) {
			t.Fatalf("sent %v, want %v", got, want)
		}
	}
	post(http.StatusCreated)
	ups := env.Sharkfin.Uploads()
	if len(ups) != 2 {
		t.Fatalf("uploads = %+v", ups)
	}
	check(1, []any{
		map[string]any{"id": "A", "allow_note": true, "label": "Still", "image": ups[0].ID},
		map[string]any{"id": "B", "allow_note": true, "label": "Cut", "media": ups[1].ID},
		map[string]any{"id": "C", "allow_note": true, "requires_note": true, "label": "Neither"},
	})

	// Refused inside the card: the files are shown below it.
	env.Sharkfin.SetRefuseMedia(true)
	post(http.StatusCreated)
	check(2, []any{
		map[string]any{"id": "A", "allow_note": true, "label": "Still"},
		map[string]any{"id": "B", "allow_note": true, "label": "Cut"},
		map[string]any{"id": "C", "allow_note": true, "requires_note": true, "label": "Neither"},
	})

	// Files of options count toward the limit; nothing is uploaded.
	card["attachment_ids"] = slices.Repeat([]string{"att_still"}, 9)
	post(http.StatusBadRequest)
	if n := len(env.Sharkfin.Uploads()); n != 4 {
		t.Fatalf("%d uploads, want 4", n)
	}
}

// uploadToItem attaches a file to a work item.
func uploadToItem(t *testing.T, base, token, itemID, filename, contentType, body string) attachmentVM {
	t.Helper()
	resp, raw := rawRequest(t, http.MethodPost, base+"/v1/items/"+itemID+"/attachments?filename="+filename, token, contentType, strings.NewReader(body), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload %s: %d %s", filename, resp.StatusCode, raw)
	}
	var a attachmentVM
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestGateCards_VideoFromItem(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	tok := env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user")
	c := harness.NewClient(base, tok)
	instID := seedReviewGate(t, c, "show", nil)
	wi := submitToReview(t, c, instID, nil)
	still := uploadToItem(t, base, tok, wi, "still.png", "image/png", "png")
	cut := uploadToItem(t, base, tok, wi, "cut.mp4", "video/mp4", "cut-bytes")
	foreign := uploadToItem(t, base, tok, submitToReview(t, c, instID, nil), "other.mp4", "video/mp4", "x")
	post := func(body map[string]any, want int) string {
		t.Helper()
		status, raw, err := c.PostJSON("/v1/items/"+wi+"/gate-card", body, nil)
		if err != nil || status != want {
			t.Fatalf("gate card %v: status=%d err=%v body=%s", body, status, err, raw)
		}
		return string(raw)
	}
	last := func(n int) harness.SharkfinQuestion {
		t.Helper()
		qs := env.Sharkfin.Questions()
		if len(qs) != n {
			t.Fatalf("%d questions, want %d: %+v", len(qs), n, qs)
		}
		return qs[n-1]
	}

	// Mixed: the video plays inside the card, the image stays an attachment.
	post(map[string]any{"item_attachment_ids": []string{still.ID, cut.ID}}, http.StatusCreated)
	q, ups := last(1), env.Sharkfin.Uploads()
	if len(ups) != 2 || string(ups[1].Body) != "cut-bytes" || ups[1].Filename != "cut.mp4" || ups[1].ContentType != "video/mp4" ||
		!slices.Equal(q.AttachmentIDs, []string{ups[0].ID, ups[1].ID}) || q.Media != ups[1].ID {
		t.Fatalf("question = %+v, uploads = %+v", q, ups)
	}
	// An image alone is shown inside the card.
	post(map[string]any{"item_attachment_ids": []string{still.ID}}, http.StatusCreated)
	if q = last(2); len(q.AttachmentIDs) != 1 || q.Media != q.AttachmentIDs[0] {
		t.Fatalf("question = %+v", q)
	}
	// Sharkfin refuses media: the card is posted without.
	env.Sharkfin.SetRefuseMedia(true)
	post(map[string]any{"item_attachment_ids": []string{"latest_video"}}, http.StatusCreated)
	if q = last(3); q.Media != "" || len(q.AttachmentIDs) != 1 {
		t.Fatalf("question = %+v", q)
	}
	env.Sharkfin.SetRefuseMedia(false)

	// From the CLI.
	cmd := exec.Command(env.Daemon.Binary(), "items", "gate-card", wi, "--item-attachment", cut.ID, "--reply-to", "@kaz", "--reply-to", "flow")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "FLOW_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Dir = t.TempDir()
	cmd.Env = append(cmd.Env, "FLOW_URL="+base, "FLOW_TOKEN="+tok, "XDG_CONFIG_HOME="+cmd.Dir, "XDG_STATE_HOME="+cmd.Dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cli: %v\n%s", err, out)
	}
	if q = last(4); q.Media == "" || !reflect.DeepEqual(q.Body["reply_to"], []any{"kaz", "flow"}) {
		t.Fatalf("question = %+v", q)
	}

	// One file of the item per option, each shown with its option.
	before := len(env.Sharkfin.Uploads())
	option := func(label, id string) map[string]any {
		return map[string]any{"label": label, "action": "approve", "attachment_id": id}
	}
	post(map[string]any{"options": []any{option("Still", still.ID), option("Cut", cut.ID)}}, http.StatusCreated)
	q, ups = last(5), env.Sharkfin.Uploads()[before:]
	if len(ups) != 2 || string(ups[0].Body) != "png" || string(ups[1].Body) != "cut-bytes" || len(q.Options) != 2 ||
		q.Options[0].Image != ups[0].ID || q.Options[1].Media != ups[1].ID || !slices.Equal(q.AttachmentIDs, []string{ups[0].ID, ups[1].ID}) {
		t.Fatalf("question = %+v, uploads = %+v", q, ups)
	}

	// Refused, without a card.
	if body := post(map[string]any{"item_attachment_ids": []string{foreign.ID}}, http.StatusBadRequest); !strings.Contains(body, "not an attachment of "+wi) {
		t.Fatalf("other item's attachment: %s", body)
	}
	env.Sharkfin.SetMaxUploadBytes(4)
	if body := post(map[string]any{"item_attachment_ids": []string{cut.ID}}, http.StatusRequestEntityTooLarge); !strings.Contains(body, "limit is 4") {
		t.Fatalf("too large: %s", body)
	}
	last(5)
}

func TestGateCards_RuleLatestVideo(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	tok := env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user")
	c := harness.NewClient(base, tok)
	instID := seedReviewGate(t, c, "show-clips", []any{map[string]any{
		"key": "ask-kaz", "on": "item.entered_step", "when": `step == "review"`,
		"do": []map[string]any{{"gate_card": map[string]any{"item_attachment_ids": []string{"latest_video"}}}},
	}})
	submit := func(files ...string) string {
		t.Helper()
		var wi struct {
			ID string `json:"id"`
		}
		if status, body, err := c.PostJSON("/v1/instances/"+instID+"/items", map[string]any{"title": "Episode"}, &wi); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d err=%v body=%s", status, err, body)
		}
		for _, f := range files {
			uploadToItem(t, base, tok, wi.ID, f, "video/mp4", f+"-bytes")
		}
		if status, body, err := c.PostJSON("/v1/items/"+wi.ID+"/transition", map[string]any{"transition_id": "trn_submit", "actor_agent_id": "show-dev"}, nil); err != nil || status != http.StatusOK {
			t.Fatalf("submit: status=%d err=%v body=%s", status, err, body)
		}
		return wi.ID
	}

	wi := submit("cut1.mp4", "cut2.mp4")
	eventually(t, "gate card", func() bool { return len(gateCards(t, c, wi)) == 1 })
	qs, ups := env.Sharkfin.Questions(), env.Sharkfin.Uploads()
	if len(qs) != 1 || len(ups) != 1 || string(ups[0].Body) != "cut2.mp4-bytes" || qs[0].Media != ups[0].ID {
		t.Fatalf("questions = %+v, uploads = %+v", qs, ups)
	}

	// Without a video the run fails and says so.
	none := submit()
	eventually(t, "failure notice", func() bool {
		return slices.ContainsFunc(env.Sharkfin.Messages(), func(m harness.SharkfinMessage) bool {
			return strings.Contains(m.Body, none) && strings.Contains(m.Body, "no video attachment")
		})
	})
	if cards := gateCards(t, c, none); len(cards) != 0 {
		t.Fatalf("cards = %+v", cards)
	}
}

// seedContentGate creates an instance whose review gate approves the item's
// content: draft --submit--> review --approve--> done.
func seedContentGate(t *testing.T, c *harness.Client) string {
	t.Helper()
	var tpl, inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/templates", map[string]any{"name": "Design"}, &tpl); err != nil || status != http.StatusCreated {
		t.Fatalf("create template: status=%d err=%v body=%s", status, err, body)
	}
	patch := map[string]any{
		"steps": []map[string]any{
			{"id": "stp_draft", "key": "draft", "name": "Draft", "type": "task", "position": 0},
			{"id": "stp_review", "key": "review", "name": "Review", "type": "gate", "position": 1,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "", "rejection_step_id": "stp_draft",
					"subject": map[string]any{"kind": "work_item_content"}}},
			{"id": "stp_done", "key": "done", "name": "Done", "type": "task", "position": 2},
		},
		"transitions": []map[string]any{
			{"id": "trn_submit", "key": "submit", "name": "Submit", "from_step_id": "stp_draft", "to_step_id": "stp_review"},
			{"id": "trn_approve", "key": "approve", "name": "Approve", "from_step_id": "stp_review", "to_step_id": "stp_done"},
			{"id": "trn_reject", "key": "reject", "name": "Reject", "from_step_id": "stp_review", "to_step_id": "stp_draft"},
		},
	}
	if status, body, err := c.PatchJSON("/v1/templates/"+tpl.ID, patch, nil); err != nil || status != http.StatusOK {
		t.Fatalf("seed template: status=%d err=%v body=%s", status, err, body)
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": tpl.ID, "team_id": "team-show", "name": "design", "key": "design",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"notify_channel": "show"}}},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d err=%v body=%s", status, err, body)
	}
	return inst.ID
}

// An edit withdraws the card of a gate that approves the item's content, and a
// click that was already on its way gets a notice instead of nothing.
func TestGateCards_EditWithdrawsCard(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	lead := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user"))
	sf := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-sharkfin", "sharkfin", "Sharkfin", "service"))
	wi := submitToReview(t, lead, seedContentGate(t, lead), map[string]any{"requester": "show-lead"})
	post := func() (card gateCardVM) {
		t.Helper()
		if status, body, err := lead.PostJSON("/v1/items/"+wi+"/gate-card", map[string]any{"for": []string{"kaz"}}, &card); err != nil || status != http.StatusCreated {
			t.Fatalf("create gate card: status=%d err=%v body=%s", status, err, body)
		}
		return card
	}
	// noticed waits for a message in the card's channel with all of parts.
	noticed := func(mention string, parts ...string) {
		t.Helper()
		eventually(t, "notice "+strings.Join(parts, ", "), func() bool {
			return slices.ContainsFunc(env.Sharkfin.Messages(), func(m harness.SharkfinMessage) bool {
				return m.Channel == "show" && slices.Contains(m.Mentions, mention) &&
					!slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(m.Body, p) })
			})
		})
	}

	old := post()
	if status, body, err := lead.PatchJSON("/v1/items/"+wi, map[string]any{"description": "Edited after the card."}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("edit: status=%d err=%v body=%s", status, err, body)
	}
	ref := "#show#" + strconv.FormatInt(old.QuestionSeq, 10)
	res := env.Sharkfin.Resolutions()
	if len(res) != 1 || res[0].Channel != "show" || res[0].Seq != strconv.FormatInt(old.QuestionSeq, 10) || !res[0].Withdrawn || !res[0].Silent ||
		res[0].Source != "flow" || res[0].Summary != "Item edited after card was posted" {
		t.Fatalf("resolutions = %+v", res)
	}
	if cards := gateCards(t, lead, wi); len(cards) != 1 || cards[0].Status != "superseded" {
		t.Fatalf("cards = %+v", cards)
	}
	noticed("show-lead", wi, ref, "was withdrawn")

	answer(t, sf, old.QuestionMessageID, 901, "kaz", []string{"A"}, "")
	if step := itemStep(t, lead, wi); step != "stp_review" || len(itemApprovals(t, lead, wi)) != 0 {
		t.Fatalf("the stale answer acted: step %s", step)
	}
	noticed("kaz", wi, ref, "was not applied")

	// A new card is for the new content.
	answer(t, sf, post().QuestionMessageID, 902, "kaz", []string{"A"}, "")
	if step := itemStep(t, lead, wi); step != "stp_done" {
		t.Fatalf("item at %s, want stp_done", step)
	}
}
