// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// attachments lists the attachments of wi_m. The answer must be the ProtoJSON
// of a ListWorkItemAttachmentsResponse, byte for byte.
func (e *mediaEnv) attachments(t *testing.T) []*flowv1.WorkItemAttachment {
	t.Helper()
	resp, raw := e.do(t, http.MethodGet, "/v1/items/wi_m/attachments", "", nil, nil)
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || ct != "application/json" {
		t.Fatalf("list: %d %q %s", resp.StatusCode, ct, raw)
	}
	var res flowv1.ListWorkItemAttachmentsResponse
	if err := wire.Unmarshal(raw, &res); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	if want, err := wire.Marshal(&res); err != nil || string(raw) != string(want) {
		t.Fatalf("got  %s\nwant %s (%v)", raw, want, err)
	}
	return res.GetAttachments()
}

func TestListAttachments_Proto(t *testing.T) {
	e := newMediaEnv(t)
	if resp, raw := e.do(t, http.MethodGet, "/v1/items/wi_m/attachments", "", nil, nil); resp.StatusCode != http.StatusOK || string(raw) != "{}" {
		t.Fatalf("no attachments: %d %s", resp.StatusCode, raw)
	}
	// A content type that isn't UTF-8 must not break the list.
	for _, ct := range []string{"text/plain", "text/plain; x=\"\xff\""} {
		if resp, raw := e.do(t, http.MethodPost, "/v1/items/wi_m/attachments?filename=notes.txt", ct, strings.NewReader("hello"), nil); resp.StatusCode != http.StatusCreated {
			t.Fatalf("upload %q: %d %s", ct, resp.StatusCode, raw)
		}
	}
	_, raw := e.do(t, http.MethodGet, "/v1/items/wi_m/attachments", "", nil, nil)
	if !strings.HasPrefix(string(raw), `{"attachments":[{`) || !strings.Contains(string(raw), `"size_bytes":"5"`) {
		t.Errorf("list = %s", raw)
	}
	atts := e.attachments(t)
	if len(atts) != 2 || atts[0].GetFilename() != "notes.txt" || atts[1].GetContentType() != "text/plain; x=\"\uFFFD\"" {
		t.Fatalf("list = %v", atts)
	}
	a := atts[0]
	if a.GetWorkItemId() != "wi_m" || a.GetContentType() != "text/plain" || a.GetSizeBytes() != 5 || a.GetSource() != "upload" || a.GetCreatedAt() == nil ||
		!a.GetUrlExpiresAt().AsTime().After(e.clock()) || !strings.Contains(a.GetDownloadUrl(), "disposition=attachment") {
		t.Errorf("attachment = %v", a)
	}
	if resp, _ := e.do(t, http.MethodGet, a.GetUrl(), "", nil, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("play: %d", resp.StatusCode)
	}
}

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
		if s.Ref != "" {
			s = api.OpenAPI().Components.Schemas.SchemaFromRef(s.Ref)
		}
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
		if p := s.Properties["size_bytes"]; p != nil && p.Type != huma.TypeString {
			t.Errorf("size_bytes is documented as %s", p.Type)
		}
	}
	body := resp.Content["application/json"].Schema
	check(body, (&flowv1.ListWorkItemAttachmentsResponse{}).ProtoReflect().Descriptor())
	check(body.Properties["attachments"].Items, (&flowv1.WorkItemAttachment{}).ProtoReflect().Descriptor())
	if slices.Contains(body.Required, "attachments") {
		t.Errorf("required: %v", body.Required)
	}
}
