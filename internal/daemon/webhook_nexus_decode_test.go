// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// The samples are the job events as the Nexus scheduler sends them today
// (ProtoJSON, int64 fields as strings).
func TestDecodeNexusJobEvent_Samples(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", "nexus", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	labels := map[string]string{"flow.work_item": "wi_abcd1234"}
	links := map[string]string{"api": "https://nexus.example.com/v1/jobs/job_0123", "web": "/jobs/job_0123"}
	artifacts := read("job_artifacts_ready.proto.json")
	for name, c := range map[string]struct {
		body []byte
		typ  string
		want workflow.NexusEventData
	}{
		"started": {read("job_started.proto.json"), workflow.NexusEventStarted,
			workflow.NexusEventData{JobID: "job_0123", State: "running", Labels: labels, Links: links}},
		"finished": {read("job_finished.proto.json"), workflow.NexusEventFinished,
			workflow.NexusEventData{JobID: "job_0123", State: "failed", Labels: labels, Links: links, Error: "step_failed", ErrorDetail: "step 0 exited 3"}},
		"artifacts ready": {artifacts, workflow.NexusEventArtifactsReady,
			workflow.NexusEventData{JobID: "job_0123", State: "collecting", Labels: labels, Links: links, Commit: strings.Repeat("2", 40),
				Artifacts: []domain.NexusArtifact{{Name: "flow-linux-amd64", Bytes: 3145728, SHA256: "aa"}}}},
		// Sizes as plain numbers (what Nexus sent before ProtoJSON) read the same.
		"artifacts ready, numbers": {[]byte(strings.ReplaceAll(string(artifacts), `"3145728"`, `3145728`)), workflow.NexusEventArtifactsReady,
			workflow.NexusEventData{JobID: "job_0123", State: "collecting", Labels: labels, Links: links, Commit: strings.Repeat("2", 40),
				Artifacts: []domain.NexusArtifact{{Name: "flow-linux-amd64", Bytes: 3145728, SHA256: "aa"}}}},
		// The receipt is sink_receipt, never the deprecated bundle_receipt.
		"finished with a sink receipt": {[]byte(`{"type":"job.finished","data":{"job_id":"job_0123","state":"done","sink_receipt":{"type":"web-bundle","ref":"p/a@c","digest":"dd"}}}`),
			workflow.NexusEventFinished, workflow.NexusEventData{JobID: "job_0123", State: "done",
				SinkReceipt: &domain.NexusSinkReceipt{Type: "web-bundle", Ref: "p/a@c", Digest: "dd"}}},
		"finished with a bundle receipt": {[]byte(`{"type":"job.finished","data":{"job_id":"job_0123","state":"done","bundle_receipt":{"project_id":"p","digest":"dd"}}}`),
			workflow.NexusEventFinished, workflow.NexusEventData{JobID: "job_0123", State: "done"}},
	} {
		t.Run(name, func(t *testing.T) {
			typ, data, known, err := decodeNexusJobEvent(c.body)
			if err != nil || !known || typ != c.typ {
				t.Fatalf("type %q, known %v, err %v", typ, known, err)
			}
			if !reflect.DeepEqual(data, c.want) {
				t.Fatalf("data = %+v\nwant  %+v", data, c.want)
			}
		})
	}
	if typ, _, known, err := decodeNexusJobEvent([]byte(`{"type":"job.later","data":{"x":1}}`)); err != nil || known || typ != "job.later" {
		t.Fatalf("unknown type: %q %v %v", typ, known, err)
	}
	if typ, _, _, err := decodeNexusJobEvent([]byte(`{"type":"job.finished","data":{"state":7}}`)); err == nil || typ != workflow.NexusEventFinished {
		t.Fatalf("mistyped: %q %v", typ, err)
	}
}
