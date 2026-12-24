// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// An item assigned to a person waits for them: auto start passes it over and no
// worker starts for it. Assigning an agent, or nobody, makes it eligible again.

// WorkerStateWaitingPerson is the WorkerInfo state of a work item without a
// worker because a person is assigned to it.
const WorkerStateWaitingPerson = "waiting_for_person"

var errAssigneeUnknown = errors.New("hive's directory does not say who the assignee is")

// assignedPerson returns the name of the person the item is assigned to, or ""
// when it is assigned to an agent or nobody. It returns an error when Hive can't
// say what the assignee is.
func (s *Service) assignedPerson(ctx context.Context, item *domain.WorkItem) (string, error) {
	who := strings.TrimSpace(item.AssignedAgentID)
	if who == "" {
		return "", nil
	}
	if s.principals == nil {
		return "", errAssigneeUnknown
	}
	list, err := s.principals.ListPrincipals(ctx)
	if err != nil {
		return "", err
	}
	var named []domain.Principal
	for _, p := range list {
		if p.Principal == who {
			return personName(p), nil
		}
		if strings.EqualFold(p.Username, who) {
			named = append(named, p)
		}
	}
	if len(named) != 1 {
		return "", errAssigneeUnknown
	}
	return personName(named[0]), nil
}

// personName returns the name of a person, or "" for any other principal.
func personName(p domain.Principal) string {
	if !strings.EqualFold(p.Kind, "user") && !strings.EqualFold(p.Kind, "human") {
		return ""
	}
	return cmp.Or(strings.TrimSpace(p.DisplayName), strings.TrimSpace(p.Username), p.Principal)
}

// waitsForPerson is assignedPerson for a start that is about to happen: when
// Hive can't say what the assignee is, it logs that and the start goes on.
func (s *Service) waitsForPerson(ctx context.Context, item *domain.WorkItem) (string, bool) {
	person, err := s.assignedPerson(ctx, item)
	if err != nil {
		log.Warn("can't tell whether the assignee is a person; starting anyway", "work_item", item.ID, "assignee", item.AssignedAgentID, "err", err)
	}
	return person, person != ""
}

// skipForPerson records that the item gets no worker because person is assigned
// to it, and posts that once: not again until the assignee changes or a worker
// has run in between.
func (s *Service) skipForPerson(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, person string) {
	ctx = context.WithoutCancel(ctx)
	s.autoStart.personMu.Lock()
	defer s.autoStart.personMu.Unlock()
	if s.personSkipRecorded(ctx, item) {
		return
	}
	log.Info("no worker started: a person is assigned", "work_item", item.ID, "assignee", item.AssignedAgentID)
	// Recorded first, so a crash loses the notice rather than repeating it.
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSkippedForPerson, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "assignee": item.AssignedAgentID, "person": person})})
	cfg, _ := runtimeConfig(inst)
	s.postWorkerMessage(ctx, inst, s.workerNotifyChannel(ctx, inst, cfg, item), item, nil, fmt.Sprintf(
		"⏸️ No worker started for %s: %s is assigned to it. To let a worker do it, assign an agent or clear the assignee; if the item is in a worker step, then run `flow items worker restart %s`.",
		itemLabel(item), cleanText(person, 100), item.ID))
}

// personSkipRecorded reports whether the item's current assignee was already
// the reason for its latest skip, with no worker since.
func (s *Service) personSkipRecorded(ctx context.Context, item *domain.WorkItem) bool {
	latest := func(t domain.AuditEventType) (*domain.AuditEvent, error) {
		events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: item.InstanceID, EventType: string(t)})
		if err != nil {
			return nil, err
		}
		var last *domain.AuditEvent
		for _, e := range events {
			var p eventPayload
			if json.Unmarshal(e.Payload, &p) == nil && p.WorkItemID == item.ID && (last == nil || !e.OccurredAt.Before(last.OccurredAt)) {
				last = e
			}
		}
		return last, nil
	}
	skip, err := latest(domain.AuditEventWorkerSkippedForPerson)
	if err != nil {
		log.Warn("skipped worker start: audit history", "work_item", item.ID, "err", err)
		return true // rather no notice than one per check
	}
	if skip == nil {
		return false
	}
	var p struct {
		Assignee string `json:"assignee"`
	}
	if json.Unmarshal(skip.Payload, &p) != nil || p.Assignee != item.AssignedAgentID {
		return false
	}
	spawned, err := latest(domain.AuditEventWorkerSpawned)
	return err != nil || spawned == nil || !spawned.OccurredAt.After(skip.OccurredAt)
}
