// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestWorkItemAttachmentToProto(t *testing.T) {
	want := filled(&flowv1.WorkItemAttachment{})
	got := WorkItemAttachmentToProto(&domain.WorkItemAttachment{
		ID: want.GetId(), WorkItemID: want.GetWorkItemId(), Filename: want.GetFilename(), ContentType: want.GetContentType(),
		SizeBytes: want.GetSizeBytes(), Source: want.GetSource(), SharkfinAttachmentID: want.GetSharkfinAttachmentId(),
		CreatedBy: want.GetCreatedBy(), CreatedAt: want.GetCreatedAt().AsTime(),
	}, AttachmentURLs{Inline: want.GetUrl(), Download: want.GetDownloadUrl(), ExpiresAt: want.GetUrlExpiresAt().AsTime()})
	if !proto.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if got := WorkItemAttachmentToProto(&domain.WorkItemAttachment{}, AttachmentURLs{}); !proto.Equal(got, &flowv1.WorkItemAttachment{}) {
		t.Errorf("empty = %v", got)
	}
}

func TestWorkItemAttachmentToProto_InvalidUTF8(t *testing.T) {
	got := WorkItemAttachmentToProto(&domain.WorkItemAttachment{ContentType: "text/\xfe"}, AttachmentURLs{})
	raw, err := wire.Marshal(got)
	if err != nil || got.GetContentType() != "text/\uFFFD" {
		t.Errorf("%s, %v", raw, err)
	}
}
