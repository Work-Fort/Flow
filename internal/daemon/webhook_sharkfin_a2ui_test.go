// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	daemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/workflow"
)

type fakeAnswerer struct {
	got []workflow.GateCardAnswer
	err error
}

func (f *fakeAnswerer) AnswerGateCard(_ context.Context, a workflow.GateCardAnswer) (string, error) {
	f.got = append(f.got, a)
	return workflow.GateCardOutcomeApproved, f.err
}

func TestSharkfinWebhook_A2UIResponded(t *testing.T) {
	const body = `{"event":"a2ui.responded","channel_id":3,"channel_uuid":"u","channel_name":"show","channel_type":"public",
		"question_message_id":123,"question_seq":45,"reply_message_id":130,"reply_seq":46,"responder":"kaz",
		"responder_type":"user","selected_ids":[],"other_text":"needs work","responded_at":"2026-12-18T10:00:00Z"}`
	post := func(h http.Handler, b string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/webhooks/sharkfin", strings.NewReader(b)))
		return w.Code
	}
	ans := &fakeAnswerer{}
	commands := 0
	h := daemon.HandleSharkfinWebhookWith(daemon.SharkfinWebhookConfig{GateCards: ans, Commands: func(*daemon.FlowCommand) { commands++ }})
	if code := post(h, body); code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	want := workflow.GateCardAnswer{QuestionMessageID: 123, ReplyMessageID: 130, Responder: "kaz", ResponderType: "user",
		SelectedIDs: []string{}, OtherText: "needs work"}
	if len(ans.got) != 1 || !reflect.DeepEqual(ans.got[0], want) || commands != 0 {
		t.Fatalf("answers = %+v, commands = %d", ans.got, commands)
	}
	// A failure to process asks Sharkfin to deliver it again.
	ans.err = errors.New("db down")
	if code := post(h, body); code != http.StatusInternalServerError {
		t.Fatalf("status on failure = %d", code)
	}
	// Without a question it is ignored; without an answerer too.
	if code := post(h, `{"event":"a2ui.responded","responder":"kaz"}`); code != http.StatusNoContent || len(ans.got) != 2 {
		t.Fatalf("no question: %d, %d answers", code, len(ans.got))
	}
	if code := post(daemon.HandleSharkfinWebhook(nil), body); code != http.StatusNoContent {
		t.Fatalf("no answerer: %d", code)
	}
}

// A resolution Flow made itself (source "flow") echoes back as
// a2ui.responded; it is not an answer.
func TestSharkfinWebhook_A2UIRespondedFromFlowIgnored(t *testing.T) {
	ans := &fakeAnswerer{}
	h := daemon.HandleSharkfinWebhookWith(daemon.SharkfinWebhookConfig{GateCards: ans})
	for _, src := range []string{"flow", "Flow"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/webhooks/sharkfin", strings.NewReader(
			`{"event":"a2ui.responded","question_message_id":123,"reply_message_id":131,"responder":"kaz","selected_ids":["A"],"source":"`+src+`"}`)))
		if w.Code != http.StatusNoContent {
			t.Fatalf("status = %d", w.Code)
		}
	}
	if len(ans.got) != 0 {
		t.Fatalf("flow's own resolution applied: %+v", ans.got)
	}
}
