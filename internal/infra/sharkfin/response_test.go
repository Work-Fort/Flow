// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// TestResponseBodies reads each answer as Sharkfin writes it today (int64 as
// numbers, empty fields sent) and as ProtoJSON (int64 as strings, empty fields
// left out). Both must give the same result.
func TestResponseBodies(t *testing.T) {
	ctx := context.Background()
	const bigID = int64(1)<<53 + 1 // not exact as a float64
	notice := func(a *Adapter) (any, error) {
		return a.PostNotice(ctx, domain.ChatNotice{Channel: "flow", Content: "hi"})
	}
	message := func(a *Adapter) (any, error) { return a.PostMessage(ctx, "flow", "hi", nil) }
	config := func(a *Adapter) (any, error) { return a.MediaConfig(ctx) }
	webhooks := func(a *Adapter) (any, error) { return a.ListWebhooks(ctx) }
	ask := func(a *Adapter) (any, error) {
		id, seq, err := a.AskQuestion(ctx, domain.ChatQuestion{Channel: "flow", Question: "Ship?"})
		return []int64{id, seq}, err
	}
	upload := func(a *Adapter) (any, error) {
		return a.UploadAttachment(ctx, "flow", "r.txt", "text/plain", strings.NewReader("hi"), 2)
	}
	download := func(a *Adapter) (any, error) {
		f, err := a.DownloadAttachment(ctx, "att_1")
		if err != nil {
			return nil, err
		}
		defer f.Body.Close()
		b, err := io.ReadAll(f.Body)
		return string(b), err
	}
	for _, tt := range []struct {
		name          string
		call          func(*Adapter) (any, error)
		today, protoj string
		want          any
	}{
		{"message", message,
			`{"id":9007199254740993,"seq":45,"sent_at":"2026-12-24T12:00:00Z","channel":"flow","body":"hi","metadata":null,"new_field":1}`,
			`{"id":"9007199254740993","seq":"45","sent_at":"2026-12-24T12:00:00Z","channel":"flow","body":"hi"}`,
			bigID},
		{"notice", notice,
			`{"id":9007199254740993,"seq":45,"channel":"flow","attachments":[{"id":"att_1","size_bytes":5,"width":null,"inline":false}],"unresolved_mentions":["ghost"]}`,
			`{"id":"9007199254740993","seq":"45","channel":"flow","attachments":[{"id":"att_1","size_bytes":"5"}],"unresolved_mentions":["ghost"]}`,
			&domain.ChatNoticeResult{MessageID: bigID, UnresolvedMentions: []string{"ghost"}}},
		{"notice, all mentions resolved", notice, `{"id":7,"unresolved_mentions":null}`, `{"id":"7"}`,
			&domain.ChatNoticeResult{MessageID: 7}},
		{"question", ask,
			`{"id":9007199254740993,"seq":45,"channel":"flow","body":"Ship?","prompt":{"kind":"question","options":[]}}`,
			`{"id":"9007199254740993","seq":"45","channel":"flow","body":"Ship?","prompt":{"kind":"question"}}`,
			[]int64{bigID, 45}},
		{"media config", config,
			`{"enabled":true,"max_upload_bytes":5368709120,"max_attachments":10,"inline_types":["image/png"],"pending_ttl_seconds":3600,"supports_range_requests":true}`,
			`{"enabled":true,"max_upload_bytes":"5368709120","max_attachments":10,"inline_types":["image/png"],"pending_ttl_seconds":"3600","supports_range_requests":true}`,
			&domain.ChatMediaConfig{Enabled: true, MaxUploadBytes: 5 << 30, MaxAttachments: 10}},
		{"media off", config, `{"enabled":false}`, `{}`, &domain.ChatMediaConfig{}},
		{"upload", upload,
			`{"attachment":{"id":"att_1","filename":"r.txt","content_type":"text/plain","size_bytes":2,"inline":false,"url":"/media/att_1"}}`,
			`{"attachment":{"id":"att_1","filename":"r.txt","content_type":"text/plain","size_bytes":"2","url":"/media/att_1"}}`,
			"att_1"},
		{"attachment urls", download,
			`{"urls":{"att_1":{"url":"/media/att_1","url_expires_at":""}}}`,
			`{"urls":{"att_1":{"url":"/media/att_1"}}}`,
			"file"},
		{"registered webhook", func(a *Adapter) (any, error) { return a.RegisterWebhook(ctx, "http://flow/hook") },
			`{"id":"wh_1","url":"http://flow/hook","active":true,"format":"proto","secret":"s"}`,
			`{"id":"wh_1","url":"http://flow/hook","active":true,"format":"proto"}`,
			"wh_1"},
		// Sharkfin sends a bare array today; the typed answer is a message.
		{"webhooks", webhooks,
			`[{"id":"wh_1","url":"http://a","active":true,"format":"proto"},{"id":"wh_2","url":"http://b","active":false,"format":""}]`,
			`{"webhooks":[{"id":"wh_1","url":"http://a","active":true,"format":"proto"},{"id":"wh_2","url":"http://b"}]}`,
			[]Webhook{{ID: "wh_1", URL: "http://a", Active: true, Format: "proto"}, {ID: "wh_2", URL: "http://b"}}},
		{"no webhooks", webhooks, `[]`, `{}`, []Webhook{}},
		{"null webhooks", webhooks, `null`, `{"webhooks":[]}`, []Webhook{}},
	} {
		for form, body := range map[string]string{"today": tt.today, "ProtoJSON": tt.protoj} {
			t.Run(tt.name+"/"+form, func(t *testing.T) {
				got, err := tt.call(answering(t, body))
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("got %+v, want %+v", got, tt.want)
				}
			})
		}
	}

	// An answer that isn't the expected JSON is an error, not an empty result.
	for name, call := range map[string]func(*Adapter) (any, error){
		"message": message, "notice": notice, "question": ask, "media config": config,
		"upload": upload, "attachment urls": download, "webhooks": webhooks,
	} {
		for _, body := range []string{``, `<html>`, `"text"`} {
			if got, err := call(answering(t, body)); err == nil {
				t.Errorf("%s: answer %q gave %+v and no error", name, body, got)
			}
		}
	}
}

// answering returns an adapter for a Sharkfin that answers every API call with
// body, and /media with a file.
func answering(t *testing.T, body string) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/media/") {
			body = "file"
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return newTestAdapter(t, srv)
}

// TestPostMessageBadMetadata checks that metadata that is no JSON object is
// refused, without quoting it.
func TestPostMessageBadMetadata(t *testing.T) {
	a := answering(t, `{"id":1}`)
	for _, metadata := range []string{`["secret"]`, `"secret"`, `{"secret"`} {
		_, err := a.PostMessage(context.Background(), "flow", "hi", json.RawMessage(metadata))
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", metadata, err)
		}
	}
}
