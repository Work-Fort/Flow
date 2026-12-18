// SPDX-License-Identifier: Apache-2.0
package schedules

import (
	"encoding/json"
	"fmt"
	"maps"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Event types of the Standard Webhooks and wake stream frames.
const (
	EventAgentWake     = "agent.wake"
	EventScheduleFired = "schedule.fired"
)

// Source names Flow in the EventMeta of its events.
const Source = "flow"

// structOf decodes a JSON object; nil and empty give nil.
func structOf(raw json.RawMessage) (*structpb.Struct, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%w: not a JSON object: %v", domain.ErrValidation, err)
	}
	st, err := structpb.NewStruct(m)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	return st, nil
}

// rawOf encodes a Struct as JSON; nil gives nil.
func rawOf(st *structpb.Struct) json.RawMessage {
	if st == nil {
		return nil
	}
	b, err := json.Marshal(st.AsMap())
	if err != nil {
		return nil
	}
	return b
}

func ts(t *time.Time) *timestamppb.Timestamp {
	if t == nil || t.IsZero() {
		return nil
	}
	return timestamppb.New(*t)
}

// ScheduleToProto converts s to its wire form.
func ScheduleToProto(s *domain.Schedule) *flowv1.Schedule {
	out := &flowv1.Schedule{
		Id: s.ID, Name: s.Name, AgentId: s.AgentID, ProjectId: s.ProjectID, InstanceId: s.InstanceID,
		CronExpr: s.CronExpr, RunAt: ts(s.RunAt), Prompt: s.Prompt, Target: s.Target, Enabled: s.Enabled,
		NextRunAt: ts(s.NextRunAt), LastFiredAt: ts(s.LastFiredAt), Labels: maps.Clone(s.Labels),
	}
	if s.Interval > 0 {
		out.Interval = durationpb.New(s.Interval)
	}
	out.Payload, _ = structOf(s.Payload)
	out.Metadata, _ = structOf(s.Metadata)
	return out
}

// WakeToProto converts w to its wire form.
func WakeToProto(w *domain.AgentWake) *flowv1.AgentWake {
	subject := w.ScheduleID
	if subject == "" {
		subject = w.WakeID
	}
	out := &flowv1.AgentWake{
		Meta:   &commonv1.EventMeta{Source: Source, Subject: subject},
		WakeId: w.WakeID, AgentId: w.AgentID, ScheduleId: w.ScheduleID, Name: w.Name, Reason: w.Reason,
		Prompt: w.Prompt, FiredAt: ts(&w.FiredAt), Labels: maps.Clone(w.Labels),
	}
	out.Context, _ = structOf(w.Context)
	return out
}

// WakeFromProto converts a wire wake. Fields the store sets are left empty.
func WakeFromProto(m *flowv1.AgentWake) *domain.AgentWake {
	w := &domain.AgentWake{
		WakeID: m.GetWakeId(), AgentID: m.GetAgentId(), ScheduleID: m.GetScheduleId(), Name: m.GetName(),
		Reason: m.GetReason(), Prompt: m.GetPrompt(), Labels: maps.Clone(m.GetLabels()), Context: rawOf(m.GetContext()),
	}
	if m.GetFiredAt() != nil {
		w.FiredAt = m.GetFiredAt().AsTime()
	}
	// A wake about a work item carries its ID in the context.
	if v, ok := m.GetContext().GetFields()["work_item_id"]; ok {
		w.WorkItemID = v.GetStringValue()
	}
	return w
}

// WakeFrame is the Standard Webhooks body of w, sent as the data of a wake
// stream frame and as an agent.wake webhook.
func WakeFrame(w *domain.AgentWake) ([]byte, error) {
	return wire.MarshalStandardWebhook(EventAgentWake, w.FiredAt, WakeToProto(w))
}

// ScheduleFiredEvent is the schedule.fired event of s firing at firedAt.
func ScheduleFiredEvent(s *domain.Schedule, firedAt time.Time, attempt uint32) *flowv1.ScheduleFired {
	out := &flowv1.ScheduleFired{
		Meta:       &commonv1.EventMeta{Source: Source, Subject: s.ID},
		ScheduleId: s.ID, Name: s.Name, AgentId: s.AgentID, ProjectId: s.ProjectID, InstanceId: s.InstanceID,
		Prompt: s.Prompt, FiredAt: timestamppb.New(firedAt), Attempt: attempt, Labels: maps.Clone(s.Labels),
	}
	out.Payload, _ = structOf(s.Payload)
	return out
}
