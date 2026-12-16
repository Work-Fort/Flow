// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Every call must use the scheme that Sharkfin accepts for the kind of key.
func TestAdapter_AuthorizationScheme(t *testing.T) {
	for key, want := range map[string]string{
		"sfk_0123": "Bearer sfk_0123",
		"wf-svc_x": "ApiKey-v1 wf-svc_x",
		"":         "",
	} {
		var got []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.Header.Get("Authorization"))
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		defer srv.Close()
		a, ctx := New(srv.URL, key), context.Background()
		calls := []func() error{
			func() error { return a.Register(ctx) },
			func() error { return a.CreateChannel(ctx, "c", true) },
			func() error { return a.JoinChannel(ctx, "c") },
			func() error { _, err := a.PostMessage(ctx, "c", "m", nil); return err },
			func() error { _, err := a.PostNotice(ctx, domain.ChatNotice{Channel: "c", Content: "m"}); return err },
			func() error { _, err := a.RegisterWebhook(ctx, "http://flow"); return err },
			func() error { _, err := a.ListWebhooks(ctx); return err },
		}
		for i, call := range calls {
			if err := call(); err != nil {
				t.Errorf("key %q, call %d: %v", key, i, err)
			}
		}
		if len(got) != len(calls) {
			t.Fatalf("key %q: %d requests, want %d", key, len(got), len(calls))
		}
		for i, auth := range got {
			if auth != want {
				t.Errorf("key %q, call %d: Authorization = %q, want %q", key, i, auth, want)
			}
		}
	}
}
