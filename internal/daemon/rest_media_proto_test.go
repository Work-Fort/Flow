// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"net/http"
	"slices"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The OpenAPI document describes the list with exactly the Proto fields.
func TestListAttachments_OpenAPI(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	registerMediaRoutes(api, mux, nil, nil)
	resp := api.OpenAPI().Paths["/v1/items/{id}/attachments"].Get.Responses["200"]
	if resp == nil || len(resp.Content) != 1 || resp.Content["application/json"] == nil {
		t.Fatalf("200 = %+v", resp)
	}
	check := func(s *huma.Schema, md protoreflect.MessageDescriptor) {
		t.Helper()
		var got, want []string
		for name := range s.Properties {
			got = append(got, name)
		}
		for i := range md.Fields().Len() {
			want = append(want, string(md.Fields().Get(i).Name()))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: documented %v, Proto has %v", md.Name(), got, want)
		}
	}
	body := resp.Content["application/json"].Schema
	check(body, (&flowv1.ListWorkItemAttachmentsResponse{}).ProtoReflect().Descriptor())
	entry := body.Properties["attachments"].Items
	if entry.Ref != "" {
		entry = api.OpenAPI().Components.Schemas.SchemaFromRef(entry.Ref)
	}
	check(entry, (&flowv1.WorkItemAttachment{}).ProtoReflect().Descriptor())
}
