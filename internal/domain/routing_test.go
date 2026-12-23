// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"testing"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestQuotaSelection_ResetsAt(t *testing.T) {
	at := time.Date(2026, 12, 19, 1, 2, 3, 0, time.UTC)
	for raw, want := range map[string]time.Time{
		`"2026-12-19T01:02:03Z"`:      at,
		`"2026-12-19T02:02:03+01:00"`: at,
		`1797642123`:                  at,
		`1797642123000`:               at,
		`null`:                        {},
		`""`:                          {},
		`0`:                           {},
	} {
		var q QuotaSelection
		if err := json.Unmarshal([]byte(`{"allow":true,"resetsAt":`+raw+`}`), &q); err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		if !q.ResetsAt.Equal(want) || !q.Allow {
			t.Errorf("%s: resetsAt = %v, want %v", raw, q.ResetsAt, want)
		}
	}
	var q QuotaSelection
	if err := json.Unmarshal([]byte(`{"resetsAt":"tomorrow"}`), &q); err == nil {
		t.Error("bad resetsAt accepted")
	}
}

func TestRoutingCandidate_RoundTrip(t *testing.T) {
	raw := `{"id":"a","tier":"t","credential_source":"secret","allot":{"provider":"p","account":"a","group":"g"},"profile":{"runtime":"r","zz":[1]},"unknown":{"x":1}}`
	var c RoutingCandidate
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(c)
	if err != nil || string(b) != raw {
		t.Errorf("marshal = %s, %v", b, err)
	}
	if string(c.ProfileJSON) != `{"runtime":"r","zz":[1]}` || c.Profile.Runtime != "r" {
		t.Errorf("candidate = %+v", c)
	}
	built := RoutingCandidate{ID: "b", Profile: CandidateProfile{Runtime: "r"}}
	if b, err := json.Marshal(built); err != nil || len(b) == 0 {
		t.Errorf("built = %s, %v", b, err)
	}
}

func TestQuotaSelection_Selected(t *testing.T) {
	for raw, want := range map[string]string{
		`{"id":"claude-work:claude-opus-5-5","provider":"claude","account":"work","group":"","tier":"subscription"}`: "claude-work:claude-opus-5-5",
		`"b:m"`: "b:m",
		`null`:  "",
		`""`:    "",
	} {
		var q QuotaSelection
		if err := json.Unmarshal([]byte(`{"allow":true,"selected":`+raw+`}`), &q); err != nil {
			t.Errorf("selected %s: %v", raw, err)
			continue
		}
		if q.Selected != want {
			t.Errorf("selected %s = %q, want %q", raw, q.Selected, want)
		}
	}
	var q QuotaSelection
	if err := json.Unmarshal([]byte(`{"allow":false}`), &q); err != nil || q.Selected != "" {
		t.Errorf("absent selected = %q, %v", q.Selected, err)
	}
	for _, raw := range []string{`1`, `["a"]`, `true`, `{"id":1}`} {
		if err := json.Unmarshal([]byte(`{"selected":`+raw+`}`), &q); err == nil {
			t.Errorf("selected %s accepted", raw)
		}
	}
}

// Flow reads the candidate as Proto defines it.
func TestRoutingCandidate_CredentialShare(t *testing.T) {
	for _, share := range []string{"claude-work", "workfort-auth/claude-work", ""} {
		b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(&hivev1.RoutingCandidate{Id: "a", CredentialSource: CredentialSourceAuthShare, CredentialShare: share})
		if err != nil {
			t.Fatal(err)
		}
		var c RoutingCandidate
		if err := json.Unmarshal(b, &c); err != nil || c.CredentialShare != share {
			t.Errorf("%s: %+v, %v", b, c, err)
		}
		c.Raw = nil
		var again RoutingCandidate
		if b, err := json.Marshal(c); err != nil || json.Unmarshal(b, &again) != nil || again.CredentialShare != share {
			t.Errorf("written as %s, %v", b, err)
		}
	}
}

func TestQuotaSelection_BooleanFreshStale(t *testing.T) {
	var q QuotaSelection
	if err := json.Unmarshal([]byte(`{"allow":true,"selected":{"id":"a"},"fresh":true,"stale":false}`), &q); err != nil {
		t.Fatal(err)
	}
	if string(q.Fresh) != "true" || string(q.Stale) != "false" {
		t.Errorf("fresh = %s, stale = %s", q.Fresh, q.Stale)
	}
}

func TestQuotaSelectRequest_OmitsEmptyOptions(t *testing.T) {
	b, err := json.Marshal(QuotaSelectRequest{Candidates: []RoutingCandidate{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != `{"candidates":[]}` {
		t.Errorf("body = %s", got)
	}
	b, _ = json.Marshal(QuotaSelectRequest{Project: "flow", Priority: "high", Strategy: "drain_soonest_reset"})
	if got, want := string(b), `{"project":"flow","priority":"high","strategy":"drain_soonest_reset","candidates":null}`; got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestRoutingCandidate_MarshalOmitsEmptyTier(t *testing.T) {
	var m map[string]json.RawMessage
	b, err := json.Marshal(RoutingCandidate{ID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["tier"]; ok {
		t.Errorf("empty tier marshaled: %s", b)
	}
	m = nil
	b, err = json.Marshal(RoutingCandidate{ID: "a", Tier: "subscription"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if got := string(m["tier"]); got != `"subscription"` {
		t.Errorf("tier = %s in %s", got, b)
	}
}
