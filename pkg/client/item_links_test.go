// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestItemLinks(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		in["id"], in["work_item_id"] = "ext_1", "wi_a"
		_ = json.NewEncoder(w).Encode(in)
	}))
	defer srv.Close()
	c, err := (&Options{BaseURL: srv.URL}).NewAPIClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	l, err := c.LinkItem(ctx, "wi_a", ItemLinkInput{Adapter: "flow", ServiceType: "blocks", ExternalID: "wi_b"})
	if err != nil || l.ID != "ext_1" || l.WorkItemID != "wi_a" || l.ServiceType != "blocks" || l.ExternalID != "wi_b" {
		t.Fatalf("LinkItem = %+v, %v", l, err)
	}
	if err := c.UnlinkItem(ctx, "wi_a", ItemLinkInput{Adapter: "github", ServiceType: "pull_request", ExternalID: "org/pub#1"}); err != nil {
		t.Fatal(err)
	}
	if want := "DELETE /v1/items/wi_a/links?adapter=github&external_id=org%2Fpub%231&service_type=pull_request"; got[1] != want {
		t.Errorf("unlink request = %s, want %s", got[1], want)
	}
}
