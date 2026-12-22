// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

// protoSample decodes a JSON sample of the Proto version in go.mod into m
// and returns its bytes.
func protoSample(t *testing.T, name string, m proto.Message) []byte {
	t.Helper()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatalf("locate Proto: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "samples", "common", "v1", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.Unmarshal(raw, m); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return bytes.TrimSpace(raw)
}

func sampleID(t *testing.T, id string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A row holding a sample's values is sent as that sample, less the fields
// Flow has no value for.
func TestNotificationFrameMatchesProtoSamples(t *testing.T) {
	for _, name := range []string{"notification.json", "notification_minimal.json"} {
		t.Run(name, func(t *testing.T) {
			var want commonv1.Notification
			protoSample(t, name, &want)
			raw, err := notificationFrame(&domain.Notification{
				ID: sampleID(t, want.GetId()), Kind: domain.NotificationKindNotification,
				WorkItemID: "wi_1", Channel: want.GetChannel(), Title: want.GetTitle(), Body: want.GetBody(),
				Urgency: want.GetUrgency(), Route: want.GetRoute(), SentAt: want.GetSentAt().AsTime(),
			})
			if err != nil {
				t.Fatal(err)
			}
			var got commonv1.Notification
			if err := wire.Unmarshal(raw, &got); err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			if id := got.GetMetadata().GetFields()["work_item_id"].GetStringValue(); id != "wi_1" {
				t.Errorf("metadata.work_item_id = %q in %s", id, raw)
			}
			want.ChannelUuid, want.ChannelType, want.From, want.FromType, want.Sound = "", "", "", "", nil
			want.Metadata, got.Metadata = nil, nil // each service's own extras
			if !proto.Equal(&got, &want) {
				t.Errorf("got %v\nwant %v", &got, &want)
			}
		})
	}
	t.Run("notification_dismissed.json", func(t *testing.T) {
		var d commonv1.NotificationDismissed
		want := protoSample(t, "notification_dismissed.json", &d)
		got, err := notificationFrame(&domain.Notification{
			ID: 1, Kind: domain.NotificationKindDismiss, Channel: d.GetChannel(), UpToID: sampleID(t, d.GetUpToId()),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("got %s\nwant %s", got, want)
		}
	})
}

// The exact bytes of a full Flow notification: string IDs beyond the range
// of a JSON number, snake_case names, and nothing lost by the Proto decoder.
func TestNotificationFrameWire(t *testing.T) {
	raw, err := notificationFrame(&domain.Notification{
		ID: 9007199254740993, Kind: domain.NotificationKindNotification,
		ProjectID: "prj_1", InstanceID: "ins_1", WorkItemID: "wi_1", Channel: "wi_1",
		Title: "Sign it", Body: "Assigned to you", Urgency: domain.NotificationUrgencyActive,
		Route: "/flow/work-items/wi_1", Action: domain.NotificationActionAssigned, StepID: "stp_1",
		SentAt: time.Date(2026, 12, 17, 8, 30, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":"9007199254740993","channel":"wi_1","title":"Sign it","body":"Assigned to you","urgency":"active",` +
		`"route":"/flow/work-items/wi_1","sent_at":"2026-12-17T08:30:00Z",` +
		`"metadata":{"action":"assigned","instance_id":"ins_1","project_id":"prj_1","step_id":"stp_1","work_item_id":"wi_1"}}`
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
	var n commonv1.Notification
	if err := wire.Unmarshal(raw, &n); err != nil {
		t.Fatal(err)
	}
	if back, err := wire.Marshal(&n); err != nil || !bytes.Equal(back, raw) {
		t.Fatalf("round trip: %s, %v", back, err)
	}
}
