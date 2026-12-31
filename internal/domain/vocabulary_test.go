// SPDX-License-Identifier: Apache-2.0
package domain_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestVocabulary_RenderEvent_SDLCTaskAssigned(t *testing.T) {
	v := &domain.Vocabulary{
		ID:   "voc_sdlc",
		Name: "sdlc",
		Events: []domain.VocabularyEvent{{
			ID:              "ve_task_assigned",
			VocabularyID:    "voc_sdlc",
			EventType:       "task_assigned",
			MessageTemplate: "Task assigned: {{.WorkItem.Title}} → {{.AgentName}}",
			MetadataKeys:    []string{"agent_id", "role"},
		}},
	}
	text, meta, err := v.RenderEvent("task_assigned", domain.VocabularyContext{
		WorkItem:  &domain.WorkItem{Title: "Refactor parser"},
		AgentName: "agent-7",
		Payload:   map[string]any{"agent_id": "a_7", "role": "developer", "ignored": "x"},
	})
	if err != nil {
		t.Fatalf("RenderEvent: %v", err)
	}
	want := "Task assigned: Refactor parser → agent-7"
	if text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil {
		t.Fatalf("metadata not JSON: %v", err)
	}
	if m["event_type"] != "task_assigned" || m["agent_id"] != "a_7" || m["role"] != "developer" {
		t.Errorf("metadata = %v", m)
	}
	if _, leaked := m["ignored"]; leaked {
		t.Errorf("metadata leaked unauthorised payload key 'ignored': %v", m)
	}
}

func TestVocabulary_RenderEvent_UnknownEventReturnsErr(t *testing.T) {
	v := &domain.Vocabulary{ID: "voc_x", Events: nil}
	_, _, err := v.RenderEvent("nope", domain.VocabularyContext{})
	if !errors.Is(err, domain.ErrEventNotInVocabulary) {
		t.Errorf("err = %v, want ErrEventNotInVocabulary", err)
	}
}

func TestVocabulary_RenderEvent_NoCrashOnNilFields(t *testing.T) {
	v := &domain.Vocabulary{
		ID: "voc_x",
		Events: []domain.VocabularyEvent{{
			EventType:       "x",
			MessageTemplate: "title={{.WorkItem.Title}} agent={{.AgentName}}",
		}},
	}
	text, _, err := v.RenderEvent("x", domain.VocabularyContext{})
	if err != nil {
		t.Fatalf("RenderEvent: %v", err)
	}
	if !strings.Contains(text, "<no value>") {
		t.Errorf("expected text/template <no value> sentinel, got %q", text)
	}
}

func TestVocabulary_RenderEvent_CommitLandedAuthor(t *testing.T) {
	templates := map[string]string{
		"guarded": `Commit on {{index .Payload "branch"}}: {{index .Payload "commit_sha"}}{{with index .Payload "author"}} by {{.}}{{end}}`,
		"stored":  `Commit on {{index .Payload "branch"}}: {{index .Payload "commit_sha"}} by {{index .Payload "author"}}`,
	}
	cases := map[string]struct {
		payload map[string]any
		want    string
	}{
		"author":       {map[string]any{"branch": "main", "commit_sha": "abc", "author": "alice"}, "Commit on main: abc by alice"},
		"empty author": {map[string]any{"branch": "main", "commit_sha": "abc", "author": ""}, "Commit on main: abc"},
		"no author":    {map[string]any{"branch": "main", "commit_sha": "abc"}, "Commit on main: abc"},
	}
	for tn, tmpl := range templates {
		for cn, c := range cases {
			t.Run(tn+"/"+cn, func(t *testing.T) {
				v := &domain.Vocabulary{Events: []domain.VocabularyEvent{{EventType: "commit_landed", MessageTemplate: tmpl}}}
				got, _, err := v.RenderEvent("commit_landed", domain.VocabularyContext{Payload: c.payload})
				if err != nil {
					t.Fatal(err)
				}
				if got != c.want {
					t.Errorf("text = %q, want %q", got, c.want)
				}
			})
		}
	}
}
