// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAskQuestion(t *testing.T) {
	var got map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.EscapedPath()
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":123,"seq":45,"channel":"review","channel_uuid":"u","body":"q","prompt":{}}`))
	}))
	defer srv.Close()
	a := NewWithConfig(Config{BaseURL: srv.URL, APIKey: "sfk_x"})
	id, seq, err := a.AskQuestion(context.Background(), domain.ChatQuestion{
		Channel: "review", Question: "Ship?", AllowOther: true, For: []string{"kaz"}, ReplyTo: []string{"workfort-designer"},
		Options:       []domain.ChatQuestionOption{{ID: "A", Label: "Approve", AttachmentID: "att_1"}, {ID: "B", Label: "Reject", AttachmentID: "att_3", Video: true}, {ID: "C", Label: "Later"}},
		AttachmentIDs: []string{"att_2"},
	})
	if err != nil || id != 123 || seq != 45 {
		t.Fatalf("ask = %d, %d, %v", id, seq, err)
	}
	want := map[string]any{
		"question": "Ship?", "other": true, "for": []any{"kaz"}, "reply_to": []any{"workfort-designer"}, "attachment_ids": []any{"att_2", "att_1", "att_3"},
		"options": []any{
			map[string]any{"id": "A", "label": "Approve", "image": "att_1"},
			map[string]any{"id": "B", "label": "Reject", "media": "att_3"},
			map[string]any{"id": "C", "label": "Later"},
		},
	}
	if path != "POST /api/v1/channels/review/ask" || !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %s %v", path, got)
	}
}

func TestDownloadAttachment(t *testing.T) {
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			t.Errorf("external URL got Authorization %q", a)
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Disposition", `attachment; filename="clip.mp4"`)
		_, _ = w.Write([]byte("video"))
	}))
	defer ext.Close()

	mux := http.NewServeMux()
	var urlsAuth, mediaAuth string
	var sent []map[string]any
	mux.HandleFunc("POST /api/v1/attachments/urls", func(w http.ResponseWriter, r *http.Request) {
		urlsAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent = append(sent, body)
		urls := map[string]any{}
		for _, id := range body["ids"].([]any) {
			switch id {
			case "att_media", "att_gone", "att_denied", "att_broken":
				urls[id.(string)] = map[string]string{"url": "/media/" + id.(string) + "?sig=x", "url_expires_at": "2026-12-18T12:00:00Z"}
			case "att_ext":
				urls["att_ext"] = map[string]string{"url": ext.URL + "/bucket/att_ext?X-Amz-Signature=x", "url_expires_at": "2026-12-18T12:00:00Z"}
			case "att_nourl":
				urls["att_nourl"] = map[string]string{"url": ""}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"urls": urls})
	})
	mux.HandleFunc("GET /media/att_media", func(w http.ResponseWriter, r *http.Request) {
		mediaAuth = r.Header.Get("Authorization")
		if r.URL.Query().Get("sig") != "x" {
			http.Error(w, "bad sig", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Disposition", `attachment; filename="shot.png"`)
		_, _ = w.Write([]byte("png!"))
	})
	mux.HandleFunc("GET /media/att_gone", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("GET /media/att_denied", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	})
	mux.HandleFunc("GET /media/att_broken", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a := NewWithConfig(Config{BaseURL: srv.URL, APIKey: "sfk_x"})
	ctx := context.Background()

	// Relative /media URL on Sharkfin: fetched with the key.
	f, err := a.DownloadAttachment(ctx, "att_media")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f.Body)
	_ = f.Body.Close()
	if string(b) != "png!" || f.Filename != "shot.png" || f.ContentType != "image/png" || f.Size != 4 {
		t.Fatalf("media = %+v %q", f, b)
	}
	if urlsAuth != "Bearer sfk_x" || mediaAuth != "Bearer sfk_x" {
		t.Fatalf("auth: urls %q, media %q", urlsAuth, mediaAuth)
	}
	want := map[string]any{"ids": []any{"att_media"}, "disposition": "attachment", "proxy": true}
	if len(sent) != 1 || !reflect.DeepEqual(sent[0], want) {
		t.Fatalf("urls request = %v", sent)
	}

	// Absolute URL elsewhere: fetched without the key.
	f, err = a.DownloadAttachment(ctx, "att_ext")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(f.Body)
	_ = f.Body.Close()
	if string(b) != "video" || f.Filename != "clip.mp4" || f.ContentType != "video/mp4" {
		t.Fatalf("external = %+v %q", f, b)
	}

	// Left out of urls, or without a URL: not found.
	for _, id := range []string{"att_missing", "att_nourl"} {
		if _, err := a.DownloadAttachment(ctx, id); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("%s: %v", id, err)
		}
	}
	// Errors of the media download.
	if _, err := a.DownloadAttachment(ctx, "att_gone"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("gone: %v", err)
	}
	if _, err := a.DownloadAttachment(ctx, "att_denied"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("denied: %v", err)
	}
	if _, err := a.DownloadAttachment(ctx, "att_broken"); err == nil || errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("broken: %v", err)
	}
}

func TestDownloadAttachmentFilenameFallback(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/attachments/urls", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"urls":{"att_1":{"url":"/media/att_1?sig=x","url_expires_at":"2026-12-18T12:00:00Z"}}}`))
	})
	mux.HandleFunc("GET /media/att_1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("hi"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f, err := NewWithConfig(Config{BaseURL: srv.URL}).DownloadAttachment(context.Background(), "att_1")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Body.Close()
	if f.Filename != "att_1" || f.ContentType != "text/plain" || f.Size != 2 {
		t.Fatalf("fallback = %+v", f)
	}
}

// webhookServer fakes Sharkfin's webhook endpoints: list is what GET
// returns, and calls records the other requests as "METHOD path body".
type webhookServer struct {
	list        string
	postStatus  func(body string) int
	patchStatus int
	// deleteStatus is the answer to DELETE; 0 means 204.
	deleteStatus int
	calls        []string
}

func (s *webhookServer) adapter(t *testing.T) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(s.list))
			return
		}
		body, _ := io.ReadAll(r.Body)
		s.calls = append(s.calls, r.Method+" "+r.URL.Path+" "+string(body))
		if r.Method == http.MethodPatch {
			w.WriteHeader(s.patchStatus)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(cmp.Or(s.deleteStatus, http.StatusNoContent))
			return
		}
		status := http.StatusCreated
		if s.postStatus != nil {
			status = s.postStatus(string(body))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"wh_new"}`))
	}))
	t.Cleanup(srv.Close)
	return NewWithConfig(Config{BaseURL: srv.URL})
}

func TestEnsureWebhook(t *testing.T) {
	const (
		callback   = "http://flow/v1/webhooks/sharkfin"
		withFormat = `POST /api/v1/webhooks {"url":"` + callback + `","format":"proto"}`
		without    = `POST /api/v1/webhooks {"url":"` + callback + `"}`
		patch      = `PATCH /api/v1/webhooks/wh_1 {"format":"proto"}`
		deleteOld  = `DELETE /api/v1/webhooks/wh_old `
		old        = `{"id":"wh_old","url":"https://old.example/v1/webhooks/sharkfin","active":true,"format":"proto"}`
		current    = `{"id":"wh_1","url":"` + callback + `","active":true,"format":"proto"}`
		// Webhooks that only resemble Flow's: another service and other paths.
		foreign = `{"id":"wh_a","url":"https://old.example/v1/webhooks/combine","active":true},` +
			`{"id":"wh_b","url":"https://old.example/v1/webhooks/sharkfin/extra","active":true},` +
			`{"id":"wh_c","url":"https://old.example/?next=/v1/webhooks/sharkfin","active":true}`
	)
	kept := func(format string) string {
		return `[{"id":"wh_other","url":"http://other","active":true,"format":"legacy"},{"id":"wh_1","url":"` + callback + `","active":true` + format + `}]`
	}
	refuseFormat := func(body string) int {
		if strings.Contains(body, "format") {
			return http.StatusUnprocessableEntity
		}
		return http.StatusCreated
	}
	for name, c := range map[string]struct {
		srv     webhookServer
		id      string
		created bool
		wantErr bool
		calls   []string
	}{
		"created with format": {srv: webhookServer{list: `[]`}, id: "wh_new", created: true, calls: []string{withFormat}},
		"inactive does not count": {srv: webhookServer{list: `[{"id":"wh_old","url":"` + callback + `","active":false,"format":"legacy"}]`},
			id: "wh_new", created: true, calls: []string{withFormat, deleteOld}},
		"old address removed after registering": {srv: webhookServer{list: `[` + old + `,` + foreign + `]`},
			id: "wh_new", created: true, calls: []string{withFormat, deleteOld}},
		"old address removed, current kept": {srv: webhookServer{list: `[` + old + `,` + foreign + `,` + current + `]`},
			id: "wh_1", calls: []string{deleteOld}},
		"old address already gone": {srv: webhookServer{list: `[` + old + `,` + current + `]`, deleteStatus: http.StatusNotFound},
			id: "wh_1", calls: []string{deleteOld}},
		"failed removal is no error": {srv: webhookServer{list: `[` + old + `,` + current + `]`, deleteStatus: http.StatusInternalServerError},
			id: "wh_1", calls: []string{deleteOld}},
		"old address kept when registering fails": {srv: webhookServer{list: `[` + old + `]`, postStatus: func(string) int { return http.StatusServiceUnavailable }},
			wantErr: true, calls: []string{withFormat}},
		"old sharkfin refuses format on create": {srv: webhookServer{list: `[]`, postStatus: refuseFormat},
			id: "wh_new", created: true, calls: []string{withFormat, without}},
		"refused without format too": {srv: webhookServer{list: `[]`, postStatus: func(string) int { return http.StatusBadRequest }},
			wantErr: true, calls: []string{withFormat, without}},
		"outage is not retried": {srv: webhookServer{list: `[]`, postStatus: func(string) int { return http.StatusServiceUnavailable }},
			wantErr: true, calls: []string{withFormat}},
		"proto kept":                 {srv: webhookServer{list: kept(`,"format":"proto"`)}, id: "wh_1"},
		"legacy switched":            {srv: webhookServer{list: kept(`,"format":"legacy"`), patchStatus: http.StatusOK}, id: "wh_1", calls: []string{patch}},
		"no format switched":         {srv: webhookServer{list: kept(""), patchStatus: http.StatusNoContent}, id: "wh_1", calls: []string{patch}},
		"old sharkfin without patch": {srv: webhookServer{list: kept(""), patchStatus: http.StatusMethodNotAllowed}, id: "wh_1", calls: []string{patch}},
		"switch fails":               {srv: webhookServer{list: kept(`,"format":"legacy"`), patchStatus: http.StatusInternalServerError}, id: "wh_1", calls: []string{patch}},
	} {
		t.Run(name, func(t *testing.T) {
			id, created, err := c.srv.adapter(t).EnsureWebhook(context.Background(), callback)
			if id != c.id || created != c.created || (err != nil) != c.wantErr {
				t.Fatalf("EnsureWebhook = %q %v %v", id, created, err)
			}
			if !slices.Equal(c.srv.calls, c.calls) {
				t.Fatalf("calls = %q, want %q", c.srv.calls, c.calls)
			}
		})
	}
}

func TestResolveA2UI(t *testing.T) {
	var paths []string
	var bodies []map[string]any
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.EscapedPath())
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		if r.Header.Get("Authorization") != "Bearer sfk_x" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	a := NewWithConfig(Config{BaseURL: srv.URL, APIKey: "sfk_x"})
	ctx := context.Background()
	r := domain.ChatQuestionResolution{Channel: "show room", Seq: 45, MessageID: 123, Summary: "Approved in Flow by @kaz",
		ResolvedBy: "kaz", Choices: []string{"A"}, Silent: true, Source: "flow"}
	if err := a.ResolveA2UI(ctx, r); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"summary": "Approved in Flow by @kaz", "resolved_by": "kaz", "silent": true, "choices": []any{"A"}, "source": "flow"}
	if paths[0] != "POST /api/v1/channels/show%20room/messages/45/a2ui-resolve" || !reflect.DeepEqual(bodies[0], want) {
		t.Fatalf("request = %s %v", paths[0], bodies[0])
	}
	// Without a seq the message ID names the card.
	r.Seq = 0
	if err := a.ResolveQuestion(ctx, r); err != nil || paths[1] != "POST /api/v1/messages/123/a2ui-resolve" {
		t.Fatalf("by id = %s, %v", paths[1], err)
	}
	if _, sent := bodies[1]["withdrawn"]; sent {
		t.Fatalf("withdrawn sent for an answered card: %v", bodies[1])
	}
	r.Withdrawn = true
	if err := a.ResolveQuestion(ctx, r); err != nil || bodies[2]["withdrawn"] != true {
		t.Fatalf("withdrawn = %v, %v", bodies[2], err)
	}
	// Already resolved is no error; other failures are.
	status = http.StatusConflict
	if err := a.ResolveA2UI(ctx, r); err != nil {
		t.Fatalf("conflict: %v", err)
	}
	status = http.StatusInternalServerError
	if err := a.ResolveA2UI(ctx, r); err == nil {
		t.Fatal("server error accepted")
	}
	if err := a.ResolveA2UI(ctx, domain.ChatQuestionResolution{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("no message: %v", err)
	}
}

func TestAskQuestionMedia(t *testing.T) {
	var sent []map[string]any
	var answers []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent = append(sent, body)
		w.WriteHeader(answers[len(sent)-1])
		_, _ = w.Write([]byte(`{"id":123,"seq":45}`))
	}))
	defer srv.Close()
	a := NewWithConfig(Config{BaseURL: srv.URL, APIKey: "sfk_x"})
	q := domain.ChatQuestion{Channel: "review", Question: "Ship?", Options: []domain.ChatQuestionOption{{ID: "A", Label: "Approve"}},
		AttachmentIDs: []string{"att_1", "att_2"}, MediaID: "att_2"}
	for name, tc := range map[string]struct {
		answers []int
		media   []any // of each request; nil is a request without media
		ok      bool
	}{
		"taken":            {[]int{201}, []any{"att_2"}, true},
		"refused":          {[]int{400, 201}, []any{"att_2", nil}, true},
		"refused, 422":     {[]int{422, 201}, []any{"att_2", nil}, true},
		"refused entirely": {[]int{400, 400}, []any{"att_2", nil}, false},
		// The card may have been posted: not sent twice.
		"server error": {[]int{503}, []any{"att_2"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			sent, answers = nil, tc.answers
			id, seq, err := a.AskQuestion(context.Background(), q)
			if (err == nil) != tc.ok || tc.ok && (id != 123 || seq != 45) {
				t.Fatalf("ask = %d, %d, %v", id, seq, err)
			}
			var media []any
			for _, b := range sent {
				media = append(media, b["media"])
				if !reflect.DeepEqual(b["attachment_ids"], []any{"att_1", "att_2"}) {
					t.Errorf("attachment_ids = %v", b["attachment_ids"])
				}
			}
			if !reflect.DeepEqual(media, tc.media) {
				t.Fatalf("media = %v, want %v", media, tc.media)
			}
		})
	}
}

// Option pictures refused inside the card: posted below it.
func TestAskQuestionOptionPictureRefused(t *testing.T) {
	var sent []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent = append(sent, body)
		if len(sent) == 1 {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"id":123,"seq":45}`))
	}))
	defer srv.Close()
	_, _, err := NewWithConfig(Config{BaseURL: srv.URL}).AskQuestion(context.Background(), domain.ChatQuestion{
		Channel: "review", Question: "Which?", AllowOther: true,
		Options: []domain.ChatQuestionOption{{ID: "A", Label: "One", AttachmentID: "att_1"}, {ID: "B", Label: "Two", AttachmentID: "att_2", Video: true}},
	})
	if err != nil || len(sent) != 2 {
		t.Fatalf("err = %v, sent %v", err, sent)
	}
	want := map[string]any{"question": "Which?", "other": true, "attachment_ids": []any{"att_1", "att_2"},
		"options": []any{map[string]any{"id": "A", "label": "One"}, map[string]any{"id": "B", "label": "Two"}}}
	if !reflect.DeepEqual(sent[1], want) {
		t.Fatalf("retry = %v, want %v", sent[1], want)
	}
}

func TestUploadAttachmentTooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
	}))
	defer srv.Close()
	_, err := NewWithConfig(Config{BaseURL: srv.URL}).UploadAttachment(context.Background(), "review", "a.mp4", "video/mp4", http.NoBody, 0)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
}
