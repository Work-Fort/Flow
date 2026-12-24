// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestListAttachments_BothForms(t *testing.T) {
	const meta = `"id":"att_1","work_item_id":"wi_1","filename":"a.mp4","content_type":"video/mp4","source":"upload",` +
		`"created_at":"2026-12-24T00:00:00.5Z","url":"/media/att_1","url_expires_at":"2026-12-24T01:00:00Z"`
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"proto":       {`{"attachments":[{` + meta + `,"size_bytes":"5368709120"}]}`, 1},
		"proto empty": {`{}`, 0},
		"array":       {`[{` + meta + `,"size_bytes":5368709120}]`, 1},
		"array empty": {`[]`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/items/wi_1/attachments" {
					t.Errorf("path %s", r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := &APIClient{baseURL: srv.URL, httpClient: srv.Client()}
			list, err := c.ListAttachments(context.Background(), "wi_1")
			if err != nil || list == nil || len(list) != tc.want {
				t.Fatalf("list = %+v, %v", list, err)
			}
			if tc.want == 0 {
				return
			}
			a := list[0]
			if a.ID != "att_1" || a.SizeBytes != 5368709120 || a.URL != "/media/att_1" ||
				!a.CreatedAt.Equal(time.Date(2026, 12, 24, 0, 0, 0, 5e8, time.UTC)) || a.URLExpiresAt.IsZero() {
				t.Errorf("attachment = %+v", a)
			}
		})
	}
}
