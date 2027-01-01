// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAttachments(t *testing.T) {
	var uploaded, ctype, auth string
	var sent map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/media/config", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"enabled":true,"max_upload_bytes":1048576,"max_attachments":10}`))
	})
	mux.HandleFunc("POST /api/v1/channels/{channel}/attachments", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		uploaded, ctype, auth = r.PathValue("channel")+":"+r.URL.Query().Get("filename")+":"+string(b), r.Header.Get("Content-Type"), r.Header.Get("Authorization")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"attachment":{"id":"att_1","filename":"r.txt","url":"/media/att_1?sig=x"}}`))
	})
	mux.HandleFunc("POST /api/v1/channels/{channel}/messages", func(w http.ResponseWriter, r *http.Request) {
		sent = nil
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":7}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a := NewWithConfig(Config{BaseURL: srv.URL, APIKey: "sfk_test"})
	ctx := context.Background()

	mc, err := a.MediaConfig(ctx)
	if err != nil || !mc.Enabled || mc.MaxUploadBytes != 1<<20 || mc.MaxAttachments != 10 {
		t.Fatalf("media config = %+v, %v", mc, err)
	}
	id, err := a.UploadAttachment(ctx, "app", "r.txt", "text/plain; charset=utf-8", strings.NewReader("hello"), 5)
	if err != nil || id != "att_1" || uploaded != "app:r.txt:hello" || ctype != "text/plain; charset=utf-8" || auth != "Bearer sfk_test" {
		t.Fatalf("upload = %q, %v (%s, %s, %s)", id, err, uploaded, ctype, auth)
	}
	if _, err := a.PostNotice(ctx, domain.ChatNotice{Channel: "app", Content: "x", AttachmentIDs: []string{"att_1"}}); err != nil {
		t.Fatal(err)
	}
	ids, _ := sent["attachment_ids"].([]any)
	if !slices.Equal(ids, []any{"att_1"}) {
		t.Fatalf("sent = %v", sent)
	}
	if _, err := a.PostNotice(ctx, domain.ChatNotice{Channel: "app", Content: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent["attachment_ids"]; ok {
		t.Fatalf("attachment_ids sent without attachments: %v", sent)
	}
}

// A refused upload or question is a ChatError with Sharkfin's own text, without
// credentials, and the domain error of its status.
func TestRefusalsAreChatErrors(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		status int
		want   error // nil if the status has no domain error
	}{
		{http.StatusBadRequest, domain.ErrValidation},
		{http.StatusUnauthorized, nil},
		{http.StatusForbidden, nil},
		{http.StatusNotFound, domain.ErrNotFound},
		{http.StatusConflict, domain.ErrInvalidState},
		{http.StatusRequestEntityTooLarge, domain.ErrValidation},
		{http.StatusUnprocessableEntity, domain.ErrValidation},
		{http.StatusInternalServerError, nil},
	} {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":"refused sfk_abcdef123456","host":"internal"}`))
			}))
			defer srv.Close()
			a := NewWithConfig(Config{BaseURL: srv.URL})
			_, uploadErr := a.UploadAttachment(ctx, "flow", "r.txt", "text/plain", strings.NewReader("hi"), 2)
			_, _, askErr := a.AskQuestion(ctx, domain.ChatQuestion{Channel: "flow", Question: "Ship?"})
			for prefix, err := range map[string]error{"sharkfin upload to flow: ": uploadErr, "sharkfin ask in flow: ": askErr} {
				var ce *domain.ChatError
				if !errors.As(err, &ce) || ce.Status != tt.status || ce.Text != "refused [REDACTED:sharkfin_key]" {
					t.Fatalf("err = %v, want a ChatError with the scrubbed text", err)
				}
				if !strings.HasPrefix(err.Error(), prefix) {
					t.Errorf("err = %q, want it to start with %q", err, prefix)
				}
				for _, known := range []error{domain.ErrValidation, domain.ErrNotFound, domain.ErrInvalidState, domain.ErrPermissionDenied} {
					if got := errors.Is(err, known); got != (known == tt.want) {
						t.Errorf("errors.Is(%q, %q) = %v", err, known, got)
					}
				}
			}
		})
	}
}
