// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"strings"
	"testing"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"google.golang.org/protobuf/proto"
)

// TestAnswers_BothForms reads Nexus's answers as it writes them today and as
// Proto's wire package does, and expects the same message.
func TestAnswers_BothForms(t *testing.T) {
	for name, tc := range map[string]struct {
		out         func() proto.Message
		today, wire string
	}{
		"vm": {func() proto.Message { return new(nexusv1.Vm) },
			`{"id":"vm_1","name":"w","tags":null,"state":"stopped","cores":2,"memory_mib":4096,"dns":null,"draining":false,"last_exit_code":0,"exit_reason":"exited",
			  "health":null,"env":{},"started_at":"2026-12-23T10:00:00Z","stopped_at":"","future":{"x":1}}`,
			`{"id":"vm_1","name":"w","state":"stopped","cores":2,"memory_mib":4096,"last_exit_code":0,"exit_reason":"exited",
			  "started_at":"2026-12-23T10:00:00Z"}`},
		"remote devices": {func() proto.Message { return new(nexusv1.RemoteDeviceList) },
			`{"devices":[{"id":"rdev_1","kind":"adb","serial":"S","label":"","owner":"o","busy":false,"lease":null},
			  {"id":"rdev_2","kind":"adb","lease":{"lease_id":"lse_1","vm_id":"vm_1","job_id":"","leased_at":"2026-12-23T10:00:00Z"}}]}`,
			`{"devices":[{"id":"rdev_1","kind":"adb","serial":"S","owner":"o"},
			  {"id":"rdev_2","kind":"adb","lease":{"lease_id":"lse_1","vm_id":"vm_1","leased_at":"2026-12-23T10:00:00Z"}}]}`},
		"drive": {func() proto.Message { return new(nexusv1.Drive) },
			`{"id":"d_1","name":"n","size_bytes":10737418240,"read_only":false,"vm_id":"","attachments":[],"snapshot_space_bytes":0}`,
			`{"id":"d_1","name":"n","size_bytes":"10737418240"}`},
	} {
		today, wire := tc.out(), tc.out()
		if err := decodeAnswer(strings.NewReader(tc.today), today); err != nil {
			t.Errorf("%s today: %v", name, err)
		}
		if err := decodeAnswer(strings.NewReader(tc.wire), wire); err != nil {
			t.Errorf("%s wire: %v", name, err)
		}
		if !proto.Equal(today, wire) {
			t.Errorf("%s differs:\ntoday %v\nwire  %v", name, today, wire)
		}
	}
}
