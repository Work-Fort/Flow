// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	daemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func postSharkfin(h http.Handler, body []byte) int {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/webhooks/sharkfin", bytes.NewReader(body)))
	return w.Code
}

// Sharkfin's JSON (sent today) and its Proto webhooks (sent after the
// switch) give the same command and the same answer.
func TestSharkfinWebhook_Samples(t *testing.T) {
	for _, name := range []string{"sharkfin/message_new.json", "sharkfin/message_posted.proto.json"} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			var got []daemon.FlowCommand
			h := daemon.HandleSharkfinWebhook(func(c *daemon.FlowCommand) { got = append(got, *c) })
			if code := postSharkfin(h, readSample(t, name)); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			want := daemon.FlowCommand{Action: "claim", WorkItemID: "wi_abcd1234", FromAgent: "flow-dev", Channel: "flow", MessageID: 9007199254740993}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("commands = %+v", got)
			}
			if strings.Contains(logs.String(), "not readable") {
				t.Fatalf("logged a parse failure: %s", logs)
			}
		})
	}
	for _, name := range []string{"sharkfin/a2ui_responded.json", "sharkfin/a2ui_responded.proto.json"} {
		t.Run(name, func(t *testing.T) {
			ans := &fakeAnswerer{}
			h := daemon.HandleSharkfinWebhookWith(daemon.SharkfinWebhookConfig{GateCards: ans})
			if code := postSharkfin(h, readSample(t, name)); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			want := workflow.GateCardAnswer{QuestionMessageID: 9007199254740993, ReplyMessageID: 9007199254740995,
				Responder: "kazw", ResponderType: "user", SelectedIDs: []string{"A"}, OtherText: "ship it"}
			if len(ans.got) != 1 || !reflect.DeepEqual(ans.got[0], want) {
				t.Fatalf("answers = %+v", ans.got)
			}
		})
	}
	// A note goes with the option and is no free text.
	for name, body := range map[string]string{
		"json":  `{"event":"a2ui.responded","question_message_id":12,"reply_message_id":14,"responder":"kazw","responder_type":"user","selected_ids":["B"],"note":"Too wide","response_id":31}`,
		"proto": `{"type":"a2ui.responded","timestamp":"2027-01-02T10:00:00Z","data":{"message_id":"12","reply_message_id":"14","responder":{"username":"kazw","kind":"user"},"choices":["B"],"note":"Too wide","response_id":"31"}}`,
	} {
		t.Run("note "+name, func(t *testing.T) {
			ans := &fakeAnswerer{}
			if code := postSharkfin(daemon.HandleSharkfinWebhookWith(daemon.SharkfinWebhookConfig{GateCards: ans}), []byte(body)); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			want := workflow.GateCardAnswer{QuestionMessageID: 12, ReplyMessageID: 14, Responder: "kazw", ResponderType: "user",
				SelectedIDs: []string{"B"}, Note: "Too wide", ResponseID: 31}
			if len(ans.got) != 1 || !reflect.DeepEqual(ans.got[0], want) {
				t.Fatalf("answers = %+v", ans.got)
			}
		})
	}
	// Cards Flow closed itself are not answers.
	for _, name := range []string{"sharkfin/a2ui_responded_by_flow.json", "sharkfin/a2ui_responded_by_flow.proto.json"} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			ans := &fakeAnswerer{}
			h := daemon.HandleSharkfinWebhookWith(daemon.SharkfinWebhookConfig{GateCards: ans})
			if code := postSharkfin(h, readSample(t, name)); code != http.StatusNoContent || len(ans.got) != 0 {
				t.Fatalf("status = %d, answers = %+v", code, ans.got)
			}
			if strings.Contains(logs.String(), "not readable") {
				t.Fatalf("logged a parse failure: %s", logs)
			}
		})
	}
}

// IDs as strings in Sharkfin's JSON shape are read too (as after the
// change that broke Adjutant, #workfort#1990).
func TestSharkfinWebhook_StringIDs(t *testing.T) {
	ans := &fakeAnswerer{}
	h := daemon.HandleSharkfinWebhookWith(daemon.SharkfinWebhookConfig{GateCards: ans})
	body := `{"event":"a2ui.responded","question_message_id":"123","reply_message_id":"130","responder":"kaz","selected_ids":["B"]}`
	if code := postSharkfin(h, []byte(body)); code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	if len(ans.got) != 1 || ans.got[0].QuestionMessageID != 123 || ans.got[0].ReplyMessageID != 130 {
		t.Fatalf("answers = %+v", ans.got)
	}
}

// What can't be read is logged with the feed, the event type and the
// error, without the body; Sharkfin still gets 204.
func TestSharkfinWebhook_LogsUnreadable(t *testing.T) {
	cases := map[string]struct{ body, event string }{
		"json id not a number":  {`{"event":"a2ui.responded","question_message_id":"q-1","other_text":"SECRET-TEXT"}`, "a2ui.responded"},
		"proto id not a number": {`{"type":"a2ui.responded","timestamp":"2026-12-20T10:00:00Z","data":{"message_id":"m-1","other_text":"SECRET-TEXT"}}`, "a2ui.responded"},
		"proto wrong type":      {`{"type":"message.posted","timestamp":"2026-12-20T10:00:00Z","data":{"message_id":"1","body":{"SECRET-TEXT":1}}}`, "message.posted"},
		"not json":              {`SECRET-TEXT`, ""},
		"bad metadata":          {`{"event":"message.new","message_id":1,"metadata":"{SECRET-TEXT"}`, "message.new"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			ans := &fakeAnswerer{}
			commands := 0
			h := daemon.HandleSharkfinWebhookWith(daemon.SharkfinWebhookConfig{GateCards: ans, Commands: func(*daemon.FlowCommand) { commands++ }})
			if code := postSharkfin(h, []byte(c.body)); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			out := logs.String()
			if !strings.Contains(out, "feed=sharkfin_webhook") || !strings.Contains(out, "err=") ||
				(c.event != "" && !strings.Contains(out, "event="+c.event)) {
				t.Fatalf("log = %q", out)
			}
			if strings.Contains(out, "SECRET-TEXT") {
				t.Fatalf("log has the body: %q", out)
			}
			if len(ans.got) != 0 || commands != 0 {
				t.Fatalf("acted on an unreadable event: %+v, %d", ans.got, commands)
			}
		})
	}
}
