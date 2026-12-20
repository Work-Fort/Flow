// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestModelIssueEvent_NamesAreInert(t *testing.T) {
	in := domain.ModelIssue{ID: "mi_1", Account: "work\n@everyone", Model: "m`@kaz", Since: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), URL: "javascript:@kaz", DisplayName: "@admin ‮x", Reason: "weird\x00@kaz",
		Teams:  []domain.ModelIssueTeam{{Name: "@team [x](http://e)", InheritingAgents: 2}},
		Agents: []domain.ModelIssueAgent{{Name: "@root`\n"}}}
	ev, ok := modelIssueEvent(&in)
	if !ok || ev.ID != "mi_1" || ev.Trigger != domain.TriggerHiveModelIssue {
		t.Fatalf("event = %+v, %v", ev, ok)
	}
	if !ev.At.IsZero() {
		t.Errorf("At = %v, want zero: a cooldown must count from now, not from the issue's since", ev.At)
	}
	for k, v := range ev.Fields {
		if s, isStr := v.(string); isStr && strings.ContainsAny(s, "@\n\x00") {
			t.Errorf("field %s = %q has an @ or a control character", k, s)
		}
	}
	aff := ev.Fields["affected"].(string)
	if !strings.Contains(aff, "agent `＠root'`") && !strings.Contains(aff, "agent `＠root'") {
		t.Errorf("affected = %q", aff)
	}
	if ev.Fields["agent_count"] != 3 || ev.Fields["team_count"] != 1 {
		t.Errorf("counts = %v %v", ev.Fields["agent_count"], ev.Fields["team_count"])
	}
}

func TestModelIssueEvent_BoundedAndNeedsID(t *testing.T) {
	if _, ok := modelIssueEvent(&domain.ModelIssue{Account: "a", Model: "m"}); ok {
		t.Error("an issue without an ID made an event")
	}
	in := domain.ModelIssue{ID: "mi_1"}
	for range 15 {
		in.Agents = append(in.Agents, domain.ModelIssueAgent{Name: "agent"})
	}
	ev, _ := modelIssueEvent(&in)
	aff := ev.Fields["affected"].(string)
	if strings.Count(aff, "agent `agent`") != modelIssueMaxAffected || !strings.HasSuffix(aff, "and 5 more") {
		t.Errorf("affected = %q", aff)
	}
}
