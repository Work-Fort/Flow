// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"
	"time"
)

type Vocabulary struct {
	ID           string            `json:"id"`
	Key          string            `json:"key"`
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	ReleaseEvent string            `json:"release_event,omitempty"`
	Events       []VocabularyEvent `json:"events"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

type VocabularyEvent struct {
	ID              string   `json:"id"`
	VocabularyID    string   `json:"vocabulary_id"`
	EventType       string   `json:"event_type"`
	MessageTemplate string   `json:"message_template"`
	MetadataKeys    []string `json:"metadata_keys,omitempty"`
}

type VocabularyContext struct {
	Project   *Project
	WorkItem  *WorkItem
	AgentName string
	Role      string
	Payload   map[string]any
}

// safeVocabCtx wraps VocabularyContext to expose nil-safe struct accessors
// so text/template can navigate to nested fields without panicking on nil
// pointer dereferences (e.g. .WorkItem.Title when WorkItem is nil).
type safeVocabCtx struct {
	Project   *Project
	WorkItem  safeWorkItem
	AgentName string
	Role      string
	Payload   map[string]any
}

type safeWorkItem struct{ w *WorkItem }

func (s safeWorkItem) Title() string {
	if s.w == nil {
		return "<no value>"
	}
	return s.w.Title
}

func (s safeWorkItem) Priority() Priority {
	if s.w == nil {
		return ""
	}
	return s.w.Priority
}

// The built-in SDLC vocabulary used to end commit_landed with
// unguardedAuthorSuffix, which leaves a dangling " by " when the author is not
// known. Stored vocabularies still have it, so it is read as guardedAuthorSuffix.
const (
	unguardedAuthorSuffix = ` by {{index .Payload "author"}}`
	guardedAuthorSuffix   = `{{with index .Payload "author"}} by {{.}}{{end}}`
)

func guardAuthorSuffix(tmpl string) string {
	if head, ok := strings.CutSuffix(tmpl, unguardedAuthorSuffix); ok {
		return head + guardedAuthorSuffix
	}
	return tmpl
}

func (v *Vocabulary) RenderEvent(eventType string, ctx VocabularyContext) (string, json.RawMessage, error) {
	var ev *VocabularyEvent
	for i := range v.Events {
		if v.Events[i].EventType == eventType {
			ev = &v.Events[i]
			break
		}
	}
	if ev == nil {
		return "", nil, fmt.Errorf("%w: %q in vocabulary %q", ErrEventNotInVocabulary, eventType, v.Name)
	}
	t, err := template.New("event").Option("missingkey=default").Parse(guardAuthorSuffix(ev.MessageTemplate))
	if err != nil {
		return "", nil, fmt.Errorf("parse vocabulary template %q: %w", eventType, err)
	}
	safe := safeVocabCtx{
		Project:   ctx.Project,
		WorkItem:  safeWorkItem{ctx.WorkItem},
		AgentName: ctx.AgentName,
		Role:      ctx.Role,
		Payload:   ctx.Payload,
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, safe); err != nil {
		return "", nil, fmt.Errorf("render vocabulary template %q: %w", eventType, err)
	}

	meta := map[string]any{"event_type": eventType}
	for _, k := range ev.MetadataKeys {
		if val, ok := ctx.Payload[k]; ok {
			meta[k] = val
		}
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return "", nil, fmt.Errorf("marshal vocabulary metadata: %w", err)
	}
	return buf.String(), metaJSON, nil
}
