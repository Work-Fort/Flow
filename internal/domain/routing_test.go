// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"testing"
)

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
