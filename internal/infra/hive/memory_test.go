// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestMemoryClient(t *testing.T) {
	var code int
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); r.URL.Path != MemoryReviewPath || q.Get("level") != "agent" || q.Get("owner") != "app-dev" {
			t.Errorf("request = %s", r.URL)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c, err := NewMemoryClient(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body           string
		code                 int
		readable, unreadable int
		is                   error
		fails                bool
	}{
		{name: "empty, today's form", code: 200, body: `{"level":"agent","owner_id":"app-dev","owner_name":"Dev","documents":[],"unreadable":0}`},
		{name: "empty, wire form", code: 200, body: `{"level":"agent","owner_id":"app-dev"}`},
		{name: "documents", code: 200, body: `{"level":"agent","owner_id":"app-dev","documents":[{"id":"doc_1"},{"id":"doc_2"}],"unreadable":3}`, readable: 2, unreadable: 3},
		{name: "no review", code: 200, body: `{}`, fails: true},
		{name: "another agent", code: 200, body: `{"level":"agent","owner_id":"app-lead"}`, fails: true},
		{name: "forbidden", code: 403, is: domain.ErrPermissionDenied, fails: true},
		{name: "older Hive", code: 404, is: domain.ErrNotFound, fails: true},
		{name: "down", code: 503, is: domain.ErrRuntimeUnavailable, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body = tc.code, tc.body
			readable, unreadable, err := c.AgentMemory(context.Background(), "app-dev")
			if (err != nil) != tc.fails || (tc.is != nil && !errors.Is(err, tc.is)) || readable != tc.readable || unreadable != tc.unreadable {
				t.Errorf("got %d, %d, %v", readable, unreadable, err)
			}
		})
	}
}
