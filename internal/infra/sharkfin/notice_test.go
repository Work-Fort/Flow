// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_PostNotice(t *testing.T) {
	var body map[string]any
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/channels/flow/messages" || r.Header.Get("Authorization") != "ApiKey-v1 test-token" {
			t.Errorf("request = %s, auth %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		body = nil
		readJSON(t, r, &body)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 9, "unresolved_mentions": []string{"ghost"}})
	}))
	defer srv.Close()
	a := newTestAdapter(t, srv)

	// Both a new message and a repeated key count as delivered.
	for _, status = range []int{http.StatusCreated, http.StatusOK} {
		res, err := a.PostNotice(context.Background(), domain.ChatNotice{
			Channel: "flow", Content: "hi @all", Mentions: []string{"ghost"}, IdempotencyKey: "k"})
		if err != nil || res.MessageID != 9 || len(res.UnresolvedMentions) != 1 {
			t.Fatalf("status %d: res=%+v err=%v", status, res, err)
		}
		if body["idempotency_key"] != "k" {
			t.Fatalf("body = %v", body)
		}
	}

	// Without mentions an explicit empty list is sent, never an omitted field.
	if _, err := a.PostNotice(context.Background(), domain.ChatNotice{Channel: "flow", Content: "@all"}); err != nil {
		t.Fatal(err)
	}
	if m, ok := body["mentions"].([]any); !ok || len(m) != 0 {
		t.Fatalf("mentions = %#v, want []", body["mentions"])
	}
	if _, ok := body["idempotency_key"]; ok {
		t.Fatal("empty idempotency key must be omitted")
	}

	permanent := []error{domain.ErrValidation, domain.ErrNotFound, domain.ErrInvalidState}
	for code, want := range map[int]error{400: permanent[0], 422: permanent[0], 404: permanent[1], 409: permanent[2], 401: nil, 403: nil, 429: nil, 503: nil} {
		status = code
		_, err := a.PostNotice(context.Background(), domain.ChatNotice{Channel: "flow", Content: "x"})
		if err == nil {
			t.Fatalf("HTTP %d: no error", code)
		}
		for _, p := range permanent {
			if errors.Is(err, p) != (p == want) {
				t.Errorf("HTTP %d: err = %v, want class %v", code, err, want)
			}
		}
	}
}
