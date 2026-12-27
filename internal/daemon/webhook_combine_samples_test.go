// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	daemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func postCombineRaw(h http.Handler, event string, body []byte) int {
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/combine", bytes.NewReader(body))
	if event != "" {
		req.Header.Set("X-Combine-Event", event)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

// Combine's JSON (sent today, event in X-Combine-Event) and its Proto
// webhooks (Standard Webhooks, not sent yet) are read the same.
func TestCombineWebhook_Samples(t *testing.T) {
	type sample struct{ file, header string }
	for _, s := range []sample{{"combine/webhook_push.json", "push"}, {"combine/webhook_push.proto.json", ""}} {
		t.Run(s.file, func(t *testing.T) {
			logs := captureLogs(t)
			audit := &captureAudit{}
			if code := postCombineRaw(daemon.HandleCombineWebhook(audit, nil, nil), s.header, readSample(t, s.file)); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			if len(audit.events) != 1 || audit.events[0].Type != domain.AuditEventCombinePushReceived {
				t.Fatalf("audit = %+v", audit.events)
			}
			var got map[string]string
			_ = json.Unmarshal(audit.events[0].Payload, &got)
			want := map[string]string{"repo": "combine", "ref": "refs/heads/master",
				"before": "1111111111111111111111111111111111111111", "after": "2222222222222222222222222222222222222222"}
			for k, v := range want {
				if got[k] != v {
					t.Fatalf("payload %s = %q, want %q", k, got[k], v)
				}
			}
			if strings.Contains(logs.String(), "not readable") {
				t.Fatalf("logged a parse failure: %s", logs)
			}
		})
	}

	for _, s := range []sample{
		{"combine/webhook_pull_request_merged.json", "pull_request_merged"}, {"combine/webhook_pull_request_merged.proto.json", ""},
		{"combine/webhook_issue_closed.json", "issue_closed"}, {"combine/webhook_issue_closed.proto.json", ""},
	} {
		t.Run(s.file, func(t *testing.T) {
			ctx := context.Background()
			store, err := sqlite.Open("")
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
				t.Fatal(err)
			}
			if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
				ID: "ins_c", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: "sdlc",
				IntegrationConfigs: []domain.IntegrationConfig{
					{ID: "ic_c", InstanceID: "ins_c", AdapterType: "combine", Config: json.RawMessage(`{"repo":"combine"}`)},
				},
			}); err != nil {
				t.Fatal(err)
			}
			// The PR body names the item; the issue is linked already.
			if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_abcd1234", InstanceID: "ins_c", Title: "x", CurrentStepID: "stp_df_in_progress"}); err != nil {
				t.Fatal(err)
			}
			if err := store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_abcd1234", ServiceType: "issue", Adapter: "combine", ExternalID: "combine#7"}); err != nil {
				t.Fatal(err)
			}
			audit := &captureAudit{}
			h := daemon.HandleCombineWebhookWithStore(audit, nil, nil, store)
			if code := postCombineRaw(h, s.header, readSample(t, s.file)); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			wi, err := store.GetWorkItem(ctx, "wi_abcd1234")
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			_ = json.Unmarshal(wi.Fields, &fields)
			if strings.Contains(s.file, "pull_request") {
				if fields["combine_pr_number"] != float64(42) || fields["combine_pr_state"] != "merged" || fields["combine_branch"] != "feat/proto" {
					t.Fatalf("fields = %v", fields)
				}
				if len(audit.events) != 1 || !strings.Contains(string(audit.events[0].Payload), `"merged_by":"alice"`) {
					t.Fatalf("audit = %+v", audit.events)
				}
			} else if fields["combine_issue_number"] != float64(7) || fields["combine_issue_state"] != "closed" {
				t.Fatalf("fields = %v", fields)
			}
		})
	}
}

func TestCombineWebhook_LogsUnreadable(t *testing.T) {
	cases := map[string]struct{ header, body, event string }{
		"json wrong type":  {"push", `{"repository":{"name":1},"ref":"SECRET-TEXT"}`, "push"},
		"proto wrong type": {"", `{"type":"pull_request.merged","timestamp":"2026-12-20T10:00:00Z","data":{"pull_request":{"number":"SECRET-TEXT"}}}`, "pull_request_merged"},
		"not json":         {"issue_opened", `SECRET-TEXT`, "issue_opened"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			audit := &captureAudit{}
			if code := postCombineRaw(daemon.HandleCombineWebhook(audit, nil, nil), c.header, []byte(c.body)); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			out := logs.String()
			if !strings.Contains(out, "feed=combine_webhook") || !strings.Contains(out, "event="+c.event) || !strings.Contains(out, "err=") {
				t.Fatalf("log = %q", out)
			}
			if strings.Contains(out, "SECRET-TEXT") {
				t.Fatalf("log has the body: %q", out)
			}
			if len(audit.events) != 0 {
				t.Fatalf("audited an unreadable event: %+v", audit.events)
			}
		})
	}
}
