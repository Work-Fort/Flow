// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_Probe(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/health" || r.Header.Get("Authorization") != "" {
			t.Errorf("request = %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
	}))
	a := newTestAdapter(t, srv)
	for code, up := range map[int]bool{200: true, 218: true, 401: true, 404: true, 500: false, 503: false} {
		status = code
		if err := a.Probe(context.Background()); (err == nil) != up {
			t.Errorf("HTTP %d: %v", code, err)
		}
	}
	srv.Close()
	if a.Probe(context.Background()) == nil {
		t.Error("a closed server counts as up")
	}
}

func TestAdapter_OnPostFailed(t *testing.T) {
	status := http.StatusServiceUnavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":1,"seq":1}`))
	}))
	defer srv.Close()
	a := newTestAdapter(t, srv)
	failed := 0
	a.OnPostFailed(func() { failed++ })
	post := func() {
		ctx := context.Background()
		_, _ = a.PostMessage(ctx, "c", "x", nil)
		_, _ = a.PostNotice(ctx, domain.ChatNotice{Channel: "c", Content: "x"})
		_, _, _ = a.AskQuestion(ctx, domain.ChatQuestion{Channel: "c", Question: "x"})
	}
	post()
	if failed != 3 {
		t.Errorf("counted %d failures, want 3", failed)
	}
	_ = a.JoinChannel(context.Background(), "c") // no notification
	status = http.StatusCreated
	post()
	if failed != 3 {
		t.Errorf("counted %d failures after successful posts, want 3", failed)
	}
}

// A card that is posted without its media after a refusal was delivered.
func TestAdapter_OnPostFailedMediaRetry(t *testing.T) {
	refuseAll := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if refuseAll || strings.Contains(string(body), `"media"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"id":1,"seq":1}`))
	}))
	defer srv.Close()
	a := newTestAdapter(t, srv)
	failed := 0
	a.OnPostFailed(func() { failed++ })
	q := domain.ChatQuestion{Channel: "c", Question: "x", AttachmentIDs: []string{"att_1"}, MediaID: "att_1"}
	if _, _, err := a.AskQuestion(context.Background(), q); err != nil || failed != 0 {
		t.Fatalf("retried card: err = %v, counted %d failures, want 0", err, failed)
	}
	refuseAll = true
	if _, _, err := a.AskQuestion(context.Background(), q); err == nil || failed != 1 {
		t.Fatalf("refused card: err = %v, counted %d failures, want 1", err, failed)
	}
}
