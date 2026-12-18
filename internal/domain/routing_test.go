// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"testing"
	"time"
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
