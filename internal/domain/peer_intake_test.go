// SPDX-License-Identifier: Apache-2.0
package domain_test

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/wiremap"
)

type peerVectors struct {
	Requests map[string]map[string]any
	Payloads []struct {
		ID, Base      string
		Patch         map[string]any
		Valid         bool
		PayloadSHA256 string `json:"payload_sha256"`
	}
	Binding  map[string]any
	Subjects []struct {
		ID      string
		Patch   map[string]any
		Subject struct {
			Kind, Ref, Digest string
			Details           []domain.GateSubjectDetail
		}
		Action map[string]string
	}
}

func loadPeerVectors(t *testing.T) (v peerVectors) {
	t.Helper()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests/flow_peer_intake.json"))
	if err == nil {
		err = json.Unmarshal(raw, &v)
	}
	if err != nil || len(v.Payloads) == 0 || len(v.Subjects) == 0 {
		t.Fatalf("no vectors: %v", err)
	}
	return v
}

// patched applies a JSON merge patch (RFC 7396).
func patched(doc any, patch map[string]any) map[string]any {
	out := map[string]any{}
	if d, ok := doc.(map[string]any); ok {
		maps.Copy(out, d)
	}
	for k, v := range patch {
		if m, ok := v.(map[string]any); ok {
			out[k] = patched(out[k], m)
		} else if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

func TestPeerSubmissionVectors(t *testing.T) {
	v := loadPeerVectors(t)
	for _, x := range v.Payloads {
		raw, err := json.Marshal(patched(v.Requests[x.Base], x.Patch))
		if err != nil {
			t.Fatal(err)
		}
		var req flowv1.SubmitPeerIntakeRequest
		err = protojson.Unmarshal(raw, &req)
		sub := wiremap.PeerSubmissionFromProto(&req)
		if err == nil {
			err = sub.Validate()
		}
		if (err == nil) != x.Valid {
			t.Errorf("%s: %v, want valid %v", x.ID, err, x.Valid)
		} else if err == nil && sub.PayloadSHA256() != x.PayloadSHA256 {
			t.Errorf("%s: digest %s, want %s", x.ID, sub.PayloadSHA256(), x.PayloadSHA256)
		}
	}
}

func TestPeerRevisionSubjectVectors(t *testing.T) {
	v := loadPeerVectors(t)
	for _, x := range v.Subjects {
		raw, err := json.Marshal(patched(v.Binding, x.Patch))
		if err != nil {
			t.Fatal(err)
		}
		var r domain.PeerRevision
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		s := r.Subject()
		if s.Kind != x.Subject.Kind || s.Ref != x.Subject.Ref || s.Digest != x.Subject.Digest || !reflect.DeepEqual(s.Details, x.Subject.Details) || !maps.Equal(s.Action, x.Action) {
			t.Errorf("%s: got %+v\nwant %+v", x.ID, s, x.Subject)
		}
	}
}
