// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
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
		Channel: "review", Question: "Ship?", AllowOther: true, For: []string{"kaz"},
		Options:       []domain.ChatQuestionOption{{ID: "A", Label: "Approve", AttachmentID: "att_1"}, {ID: "B", Label: "Reject"}},
		AttachmentIDs: []string{"att_2"},
	})
	if err != nil || id != 123 || seq != 45 {
		t.Fatalf("ask = %d, %d, %v", id, seq, err)
	}
	want := map[string]any{
		"question": "Ship?", "multi": false, "allow_other": true, "for": []any{"kaz"}, "attachment_ids": []any{"att_2"},
		"options": []any{
			map[string]any{"id": "A", "label": "Approve", "attachment_id": "att_1"},
			map[string]any{"id": "B", "label": "Reject"},
		},
	}
	if path != "POST /api/v1/channels/review/ask" || !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %s %v", path, got)
	}
}

func TestDownloadAttachment(t *testing.T) {
	mux := http.NewServeMux()
	var auth, signedAuth string
	mux.HandleFunc("GET /api/v1/attachments/att_direct", func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Disposition", `attachment; filename="shot.png"`)
		_, _ = w.Write([]byte("png!"))
	})
	mux.HandleFunc("GET /api/v1/attachments/att_url", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"attachment":{"id":"att_url","filename":"clip.mp4","content_type":"video/mp4","url":"/media/att_url?sig=x"}}`))
	})
	mux.HandleFunc("GET /media/att_url", func(w http.ResponseWriter, r *http.Request) {
		signedAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("video"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a := NewWithConfig(Config{BaseURL: srv.URL, APIKey: "sfk_x"})
	ctx := context.Background()

	f, err := a.DownloadAttachment(ctx, "att_direct")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f.Body)
	_ = f.Body.Close()
	if string(b) != "png!" || f.Filename != "shot.png" || f.ContentType != "image/png" || f.Size != 4 || auth != "Bearer sfk_x" {
		t.Fatalf("direct = %+v %q (auth %q)", f, b, auth)
	}
	f, err = a.DownloadAttachment(ctx, "att_url")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(f.Body)
	_ = f.Body.Close()
	if string(b) != "video" || f.Filename != "clip.mp4" || f.ContentType != "video/mp4" || signedAuth != "Bearer sfk_x" {
		t.Fatalf("via url = %+v %q", f, b)
	}
	if _, err := a.DownloadAttachment(ctx, "att_missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestEnsureWebhook(t *testing.T) {
	registered := 0
	list := `[{"id":"wh_old","url":"http://flow/v1/webhooks/sharkfin","active":false}]`
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/webhooks", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(list)) })
	mux.HandleFunc("POST /api/v1/webhooks", func(w http.ResponseWriter, r *http.Request) {
		registered++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"wh_new"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a := NewWithConfig(Config{BaseURL: srv.URL})
	ctx := context.Background()
	// An inactive webhook with the URL does not count.
	if id, created, err := a.EnsureWebhook(ctx, "http://flow/v1/webhooks/sharkfin"); err != nil || id != "wh_new" || !created || registered != 1 {
		t.Fatalf("first = %q %v %v (%d)", id, created, err, registered)
	}
	list = `[{"id":"wh_other","url":"http://other","active":true},{"id":"wh_new","url":"http://flow/v1/webhooks/sharkfin","active":true}]`
	if id, created, err := a.EnsureWebhook(ctx, "http://flow/v1/webhooks/sharkfin"); err != nil || id != "wh_new" || created || registered != 1 {
		t.Fatalf("again = %q %v %v (%d)", id, created, err, registered)
	}
}
