// SPDX-License-Identifier: Apache-2.0
package tracescrub

import (
	"strings"
	"testing"

	adjutantv1 "github.com/Work-Fort/Proto/gen/go/workfort/adjutant/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

var secrets = []string{
	"sfk_abcdefgh12345678", "flk_abcdefgh12345678", "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
	"github_pat_11ABCDEFG0abcdefghij_klmnop", "sk-ant-api03-abcdefghijkl", "sk-abcdefghijklmnop1234",
	"AKIAIOSFODNN7EXAMPLE",
	"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijk",
	"-----BEGIN RSA PRIVATE KEY-----\nMIIBOgIBAAJBAKj34GkxFhD90vcNLYLInFEX6Ppy1tPf9Cnzj4p4WGeKLs1Pt8Qu\n-----END RSA PRIVATE KEY-----",
	"-----BEGIN OPENSSH PRIVATE KEY-----\nabcdef\nnever ended",
}

func TestTextRedactsKnownSecrets(t *testing.T) {
	for _, s := range secrets {
		counts := map[string]int{}
		got := Text("before "+s+" after", counts)
		if strings.Contains(got, s) || !strings.HasPrefix(got, "before [REDACTED:") || len(counts) != 1 {
			t.Errorf("%.20q -> %q (%v)", s, got, counts)
		}
	}
	for in, want := range map[string]string{
		"Authorization: Bearer abc.def-123":     "[REDACTED:authorization]",
		`curl -H "Authorization: token xyz123"`: `curl -H "[REDACTED:authorization]"`,
		"send bearer abcdefgh12345 now":         "send [REDACTED:bearer] now",
		"authorization=Basic dXNlcjpwYXNz":      "[REDACTED:authorization]",
	} {
		if got := Text(in, nil); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	for _, plain := range []string{"task-list is fine", "ask-me later", "go test ./...", "sk-short", "sfk_"} {
		if got := Text(plain, nil); got != plain {
			t.Errorf("%q changed to %q", plain, got)
		}
	}
}

func TestEventScrubsEveryField(t *testing.T) {
	secret := "sfk_abcdefgh12345678"
	args, _ := structpb.NewStruct(map[string]any{"cmd": "echo " + secret, secret: []any{secret, map[string]any{"k": secret}}})
	events := []*adjutantv1.WorkerTraceEvent{
		{Version: 1, AttemptId: "a", Seq: 1, Body: &adjutantv1.WorkerTraceEvent_Start{Start: &adjutantv1.WorkerTraceStart{
			Task: secret, Runner: secret, Model: secret,
			ToolSchemas: []*adjutantv1.WorkerTraceToolSchema{{Name: secret, Description: secret, Parameters: args}}}}},
		{Version: 1, AttemptId: "a", Seq: 2, Body: &adjutantv1.WorkerTraceEvent_AssistantText{AssistantText: &adjutantv1.WorkerTraceAssistantText{Text: secret}}},
		{Version: 1, AttemptId: "a", Seq: 3, Body: &adjutantv1.WorkerTraceEvent_ToolCall{ToolCall: &adjutantv1.WorkerTraceToolCall{CallId: "c", Name: secret, Arguments: args}}},
		{Version: 1, AttemptId: "a", Seq: 4, Body: &adjutantv1.WorkerTraceEvent_ToolResult{ToolResult: &adjutantv1.WorkerTraceToolResult{CallId: "c", Text: secret}}},
		{Version: 1, AttemptId: "a", Seq: 5, Body: &adjutantv1.WorkerTraceEvent_FinalAnswer{FinalAnswer: &adjutantv1.WorkerTraceFinalAnswer{Text: secret}}},
		{Version: 1, AttemptId: "a", Seq: 6, Body: &adjutantv1.WorkerTraceEvent_End{End: &adjutantv1.WorkerTraceEnd{Reason: secret}}},
	}
	for _, ev := range events {
		before := protojson.Format(ev)
		out, counts := Event(ev)
		b, _ := protojson.Marshal(out)
		if strings.Contains(string(b), secret) || counts[KindSharkfin] == 0 {
			t.Errorf("event %d: %s (%v)", ev.Seq, b, counts)
		}
		if protojson.Format(ev) != before {
			t.Errorf("event %d: the input was changed", ev.Seq)
		}
		if ev.Seq < 6 && !strings.Contains(string(b), `"redacted":true`) {
			t.Errorf("event %d is not marked redacted: %s", ev.Seq, b)
		}
	}
	clean := &adjutantv1.WorkerTraceEvent{Version: 1, AttemptId: "a", Seq: 1, Body: &adjutantv1.WorkerTraceEvent_AssistantText{AssistantText: &adjutantv1.WorkerTraceAssistantText{Text: "hello"}}}
	if out, counts := Event(clean); counts != nil || out.GetAssistantText().Markers != nil {
		t.Errorf("a clean event was marked: %v", counts)
	}
}
