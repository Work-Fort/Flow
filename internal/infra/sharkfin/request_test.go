// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
)

// TestRequestBodies checks the exact body of each call, and that the Proto
// type Sharkfin reads it with holds all of it.
func TestRequestBodies(t *testing.T) {
	ctx := context.Background()
	notice := func(n domain.ChatNotice) func(*Adapter) error {
		return func(a *Adapter) error { _, err := a.PostNotice(ctx, n); return err }
	}
	message := func(content, metadata string) func(*Adapter) error {
		return func(a *Adapter) error {
			_, err := a.PostMessage(ctx, "flow", content, json.RawMessage(metadata))
			return err
		}
	}
	metadata, err := structpb.NewStruct(map[string]any{"n": 7, "nested": map[string]any{"ok": true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, request, body string
		want                proto.Message // nil: no body
		call                func(*Adapter) error
	}{
		{"message", "POST /api/v1/channels/flow/messages", `{"body":"hi <@kaz>"}`,
			&sharkfinv1.SendMessageRequest{Body: "hi <@kaz>"}, message("hi <@kaz>", "")},
		{"message with metadata", "POST /api/v1/channels/flow/messages", `{"body":"hi","metadata":{"n":7,"nested":{"ok":true}}}`,
			&sharkfinv1.SendMessageRequest{Body: "hi", Metadata: metadata}, message("hi", `{"nested":{"ok":true},"n":7}`)},
		{"message with null metadata", "POST /api/v1/channels/flow/messages", `{"body":"hi"}`,
			&sharkfinv1.SendMessageRequest{Body: "hi"}, message("hi", "null")},
		{"message cut inside a character", "POST /api/v1/channels/flow/messages", `{"body":"caf` + "\uFFFD" + `"}`,
			&sharkfinv1.SendMessageRequest{Body: "caf\uFFFD"}, message("caf\xc3", "")},
		{"notice", "POST /api/v1/channels/flow/messages",
			`{"body":"hi","attachment_ids":["att_1"],"idempotency_key":"k","mentions":["kaz","flow"]}`,
			&sharkfinv1.SendMessageRequest{Body: "hi", AttachmentIds: []string{"att_1"}, IdempotencyKey: proto.String("k"),
				Mentions: &structpb.ListValue{Values: []*structpb.Value{structpb.NewStringValue("kaz"), structpb.NewStringValue("flow")}}},
			notice(domain.ChatNotice{Channel: "flow", Content: "hi", Mentions: []string{"kaz", "flow"}, IdempotencyKey: "k", AttachmentIDs: []string{"att_1"}})},
		// An omitted list would make Sharkfin read the mentions from the body.
		{"notice without mentions", "POST /api/v1/channels/flow/messages", `{"body":"@all","mentions":[]}`,
			&sharkfinv1.SendMessageRequest{Body: "@all", Mentions: &structpb.ListValue{}},
			notice(domain.ChatNotice{Channel: "flow", Content: "@all"})},
		{"public channel", "POST /api/v1/channels", `{"name":"ops","public":true}`,
			&sharkfinv1.CreateChannelRequest{Name: "ops", Public: proto.Bool(true)},
			func(a *Adapter) error { return a.CreateChannel(ctx, "ops", true) }},
		// An omitted false would mean Sharkfin's default.
		{"private channel", "POST /api/v1/channels", `{"name":"ops","public":false}`,
			&sharkfinv1.CreateChannelRequest{Name: "ops", Public: proto.Bool(false)},
			func(a *Adapter) error { return a.CreateChannel(ctx, "ops", false) }},
		{"join", "POST /api/v1/channels/ops/join", "", nil,
			func(a *Adapter) error { return a.JoinChannel(ctx, "ops") }},
		{"register", "POST /api/v1/auth/register", "", nil,
			func(a *Adapter) error { return a.Register(ctx) }},
		{"webhook", "POST /api/v1/webhooks", `{"url":"http://flow/hook","format":"proto"}`,
			&sharkfinv1.RegisterWebhookRequest{Url: "http://flow/hook", Format: proto.String("proto")},
			func(a *Adapter) error { _, err := a.RegisterWebhook(ctx, "http://flow/hook"); return err }},
		{"webhook format", "PATCH /api/v1/webhooks/wh-1", `{"format":"proto"}`,
			&sharkfinv1.UpdateWebhookRequest{Format: "proto"},
			func(a *Adapter) error { return a.SetWebhookFormat(ctx, "wh-1", "proto") }},
		{"reaction", "POST /api/v1/channels/flow/messages/7/reactions", `{"emoji":"👀"}`,
			&sharkfinv1.AddReactionRequest{Emoji: "👀"},
			func(a *Adapter) error { return a.AddReaction(ctx, "flow", 7, "👀") }},
		{"question", "POST /api/v1/channels/flow/ask",
			`{"question":"Ship?","options":[{"id":"A","label":"Yes","image":"att_1"},{"id":"B","label":"No"}],"other":true,"for":["kaz"],"attachment_ids":["att_1"]}`,
			&sharkfinv1.AskQuestionRequest{Question: "Ship?", Other: true, For: []string{"kaz"}, AttachmentIds: []string{"att_1"},
				Options: []*sharkfinv1.QuestionOption{{Id: "A", Label: "Yes", Image: "att_1"}, {Id: "B", Label: "No"}}},
			func(a *Adapter) error {
				_, _, err := a.AskQuestion(ctx, domain.ChatQuestion{Channel: "flow", Question: "Ship?", AllowOther: true, For: []string{"kaz"},
					Options: []domain.ChatQuestionOption{{ID: "A", Label: "Yes", AttachmentID: "att_1"}, {ID: "B", Label: "No"}}})
				return err
			}},
		{"resolve", "POST /api/v1/channels/flow/messages/7/a2ui-resolve",
			`{"summary":"Approved","resolved_by":"kaz","silent":true,"choices":["A"],"source":"flow"}`,
			&sharkfinv1.ResolveQuestionRequest{Summary: "Approved", ResolvedBy: "kaz", Silent: proto.Bool(true), Choices: []string{"A"}, Source: "flow"},
			func(a *Adapter) error {
				return a.ResolveQuestion(ctx, domain.ChatQuestionResolution{Channel: "flow", Seq: 7, Summary: "Approved", ResolvedBy: "kaz", Silent: true, Choices: []string{"A"}, Source: "flow"})
			}},
		{"withdraw", "POST /api/v1/channels/flow/messages/7/a2ui-resolve",
			`{"summary":"Superseded","withdrawn":true,"resolved_by":"flow","silent":true,"source":"flow"}`,
			&sharkfinv1.ResolveQuestionRequest{Summary: "Superseded", Withdrawn: true, ResolvedBy: "flow", Silent: proto.Bool(true), Source: "flow"},
			func(a *Adapter) error {
				return a.ResolveQuestion(ctx, domain.ChatQuestionResolution{Channel: "flow", Seq: 7, Summary: "Superseded", ResolvedBy: "flow", Silent: true, Withdrawn: true, Source: "flow"})
			}},
		{"decision card", "POST /api/v1/channels/flow/ask",
			`{"question":"Ship?","options":[{"id":"A","label":"Approve","allow_note":true},{"id":"B","label":"Send back","allow_note":true,"requires_note":true}],` +
				`"attachment_ids":["att_1","att_2"],"media":"att_1",` +
				`"header":{"title":"Fix it","subtitle":"Workflows · Design review · wi_1","icon":"workflow","action_label":"Open","action_url":"/flow/work-items/wi_1"},` +
				`"steps":[{"label":"Draft","state":"done"},{"label":"Review","state":"current"},{"label":"Build","state":"upcoming"}]}`,
			&sharkfinv1.AskQuestionRequest{Question: "Ship?", AttachmentIds: []string{"att_1", "att_2"}, Media: "att_1",
				Options: []*sharkfinv1.QuestionOption{{Id: "A", Label: "Approve", AllowNote: true}, {Id: "B", Label: "Send back", AllowNote: true, RequiresNote: true}},
				Header:  &sharkfinv1.PromptHeader{Title: "Fix it", Subtitle: "Workflows · Design review · wi_1", Icon: "workflow", ActionLabel: "Open", ActionUrl: "/flow/work-items/wi_1"},
				Steps:   []*sharkfinv1.PromptStep{{Label: "Draft", State: "done"}, {Label: "Review", State: "current"}, {Label: "Build", State: "upcoming"}}},
			func(a *Adapter) error {
				_, _, err := a.AskQuestion(ctx, domain.ChatQuestion{Channel: "flow", Question: "Ship?", AttachmentIDs: []string{"att_1", "att_2"}, MediaID: "att_1",
					Options: []domain.ChatQuestionOption{{ID: "A", Label: "Approve", AllowNote: true}, {ID: "B", Label: "Send back", AllowNote: true, RequiresNote: true}},
					Header:  &domain.ChatQuestionHeader{Title: "Fix it", Subtitle: "Workflows · Design review · wi_1", Icon: "workflow", ActionLabel: "Open", ActionURL: "/flow/work-items/wi_1"},
					Steps:   []domain.ChatQuestionStep{{Label: "Draft", State: "done"}, {Label: "Review", State: "current"}, {Label: "Build", State: "upcoming"}}})
				return err
			}},
		{"resolve with an outcome", "POST /api/v1/channels/flow/messages/7/a2ui-resolve",
			`{"summary":"Approved","resolved_by":"kaz","silent":true,"choices":["A"],"source":"flow","outcome":{"verb":"approved","detail":"The work moved to Build.","steps":[{"label":"Build","state":"current"}]}}`,
			&sharkfinv1.ResolveQuestionRequest{Summary: "Approved", ResolvedBy: "kaz", Silent: proto.Bool(true), Choices: []string{"A"}, Source: "flow",
				Outcome: &sharkfinv1.PromptOutcome{Verb: "approved", Detail: "The work moved to Build.", Steps: []*sharkfinv1.PromptStep{{Label: "Build", State: "current"}}}},
			func(a *Adapter) error {
				return a.ResolveQuestion(ctx, domain.ChatQuestionResolution{Channel: "flow", Seq: 7, Summary: "Approved", ResolvedBy: "kaz", Silent: true, Choices: []string{"A"}, Source: "flow",
					Outcome: &domain.ChatQuestionOutcome{Verb: "approved", Detail: "The work moved to Build.", Steps: []domain.ChatQuestionStep{{Label: "Build", State: "current"}}}})
			}},
		{"outcome", "POST /api/v1/messages/9/a2ui-outcome",
			`{"outcome":{"verb":"sent back","detail":"The work moved to Draft."},"response_id":"31"}`,
			&sharkfinv1.UpdatePromptOutcomeRequest{ResponseId: 31, Outcome: &sharkfinv1.PromptOutcome{Verb: "sent back", Detail: "The work moved to Draft."}},
			func(a *Adapter) error {
				return a.UpdateQuestionOutcome(ctx, 9, 31, domain.ChatQuestionOutcome{Verb: "sent back", Detail: "The work moved to Draft."})
			}},
		// An omitted false would mean silent.
		{"resolve with a reply", "POST /api/v1/messages/9/a2ui-resolve", `{"summary":"Approved","silent":false}`,
			&sharkfinv1.ResolveQuestionRequest{Summary: "Approved", Silent: proto.Bool(false)},
			func(a *Adapter) error {
				return a.ResolveQuestion(ctx, domain.ChatQuestionResolution{MessageID: 9, Summary: "Approved"})
			}},
		{"attachment urls", "POST /api/v1/attachments/urls", `{"ids":["att_1"],"disposition":"attachment","proxy":true}`,
			&sharkfinv1.CreateAttachmentUrlsRequest{Ids: []string{"att_1"}, Disposition: "attachment", Proxy: true},
			func(a *Adapter) error {
				f, err := a.DownloadAttachment(ctx, "att_1")
				if err == nil {
					err = f.Body.Close()
				}
				return err
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var request, body string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/media/att_1" {
					return
				}
				raw, _ := io.ReadAll(r.Body)
				request, body = r.Method+" "+r.URL.Path, string(raw)
				_, _ = io.WriteString(w, map[bool]string{
					true:  `{"id":"wh-1"}`,
					false: `{"id":1,"seq":1,"urls":{"att_1":{"url":"/media/att_1"}}}`,
				}[r.URL.Path == "/api/v1/webhooks"])
			}))
			defer srv.Close()
			if err := tt.call(newTestAdapter(t, srv)); err != nil {
				t.Fatal(err)
			}
			if request != tt.request || body != tt.body {
				t.Fatalf("sent %s\n%s\nwant %s\n%s", request, body, tt.request, tt.body)
			}
			if tt.want == nil {
				return
			}
			// Unlike the wire helpers, this refuses a key the type doesn't have.
			got := tt.want.ProtoReflect().New().Interface()
			if err := protojson.Unmarshal([]byte(body), got); err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(got, tt.want) {
				t.Errorf("decoded %v, want %v", got, tt.want)
			}
		})
	}
}
