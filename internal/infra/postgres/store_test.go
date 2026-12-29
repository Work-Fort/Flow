// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/postgres"
)

// dsn returns FLOW_DB with synchronous_commit off. Nearly every test migrates
// an empty schema, and each migration commits on its own; not waiting for the
// disk each time saves about a fifth of the run. Only what survives a server
// crash changes, which no test here covers.
func dsn(t *testing.T) string {
	t.Helper()
	v := os.Getenv("FLOW_DB")
	if v == "" {
		t.Fatal("FLOW_DB not set — the mise test runner sets a default; if you're running `go test` directly, set FLOW_DB=postgres://postgres@127.0.0.1/flow_test?sslmode=disable")
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		t.Fatal("FLOW_DB is not a Postgres URL")
	}
	q := u.Query()
	q.Set("synchronous_commit", "off")
	u.RawQuery = q.Encode()
	return u.String()
}

func resetSchema(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("resetSchema open: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`
        DROP SCHEMA IF EXISTS public CASCADE;
        CREATE SCHEMA public;
        GRANT ALL ON SCHEMA public TO PUBLIC;
    `); err != nil {
		t.Fatalf("resetSchema exec: %v", err)
	}
}

// openTestStore returns a store backed by a freshly-reset PG schema.
// Each call truncates all schema state, then runs migrations from
// scratch. This makes every test independent of every other test in
// the suite. Cost: ~30-60 ms per call on CI Postgres for the
// drop/create + 3 goose migrations; acceptable for v1 (~13 tests in
// this package, run sequentially within the suite).
func openTestStore(t *testing.T) domain.Store {
	t.Helper()
	d := dsn(t)
	resetSchema(t, d)
	s, err := postgres.Open(d)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func newID(prefix string) string {
	id := strings.ReplaceAll(uuid.New().String(), "-", "")
	return fmt.Sprintf("%s_%s", prefix, id[:8])
}

func TestStoreOpen(t *testing.T) {
	s := openTestStore(t)
	if err := s.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestTemplateRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	templateID := newID("tpl")
	step1ID := newID("stp")
	step2ID := newID("stp")
	transID := newID("tr")

	tmpl := &domain.WorkflowTemplate{
		ID:          templateID,
		Name:        "PG Test Template",
		Description: "A test template",
		Version:     1,
		Steps: []domain.Step{
			{ID: step1ID, TemplateID: templateID, Key: "start", Name: "Start", Type: domain.StepTypeTask, Position: 0},
			{ID: step2ID, TemplateID: templateID, Key: "end", Name: "End", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{
			{
				ID: transID, TemplateID: templateID,
				Key: "start_to_end", Name: "Start to End",
				FromStepID: step1ID, ToStepID: step2ID,
			},
		},
	}

	if err := s.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}

	got, err := s.GetTemplate(ctx, templateID)
	if err != nil {
		t.Fatalf("GetTemplate: %v", err)
	}
	if got.Name != tmpl.Name {
		t.Errorf("Name mismatch: got %q, want %q", got.Name, tmpl.Name)
	}
	if len(got.Steps) != 2 {
		t.Errorf("want 2 steps, got %d", len(got.Steps))
	}
	if len(got.Transitions) != 1 {
		t.Errorf("want 1 transition, got %d", len(got.Transitions))
	}

	list, err := s.ListTemplates(ctx)
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	found := false
	for _, tl := range list {
		if tl.ID == templateID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("template %q not found in list", templateID)
	}

	if err := s.DeleteTemplate(ctx, templateID); err != nil {
		t.Fatalf("DeleteTemplate: %v", err)
	}
}

func TestWorkItemTransitionFlow(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	templateID := newID("tpl")
	step1ID := newID("stp")
	step2ID := newID("stp")
	transID := newID("tr")
	instanceID := newID("ins")
	workItemID := newID("wi")

	tmpl := &domain.WorkflowTemplate{
		ID: templateID, Name: "PG Flow Test", Version: 1,
		Steps: []domain.Step{
			{ID: step1ID, TemplateID: templateID, Key: "s1", Name: "Step 1", Type: domain.StepTypeTask, Position: 0},
			{ID: step2ID, TemplateID: templateID, Key: "s2", Name: "Step 2", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{
			{ID: transID, TemplateID: templateID, Key: "s1_s2", Name: "S1 to S2", FromStepID: step1ID, ToStepID: step2ID},
		},
	}
	if err := s.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	t.Cleanup(func() { s.DeleteTemplate(ctx, templateID) })

	inst := &domain.WorkflowInstance{
		ID: instanceID, TemplateID: templateID, TemplateVersion: 1,
		TeamID: "team1", Name: "PG Test Instance", Status: domain.InstanceStatusActive,
	}
	if err := s.CreateInstance(ctx, inst); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}

	wi := &domain.WorkItem{
		ID: workItemID, InstanceID: instanceID, Title: "Feature A",
		CurrentStepID: step1ID, Priority: domain.PriorityNormal,
	}
	if err := s.CreateWorkItem(ctx, wi); err != nil {
		t.Fatalf("CreateWorkItem: %v", err)
	}

	// Transition to step 2
	wi.CurrentStepID = step2ID
	if err := s.UpdateWorkItem(ctx, wi); err != nil {
		t.Fatalf("UpdateWorkItem: %v", err)
	}

	h := &domain.TransitionHistory{
		ID: newID("th"), WorkItemID: workItemID,
		FromStepID: step1ID, ToStepID: step2ID, TransitionID: transID,
		TriggeredBy: "agent1", Timestamp: time.Now().UTC(),
	}
	if err := s.RecordTransition(ctx, h); err != nil {
		t.Fatalf("RecordTransition: %v", err)
	}

	history, err := s.GetTransitionHistory(ctx, workItemID)
	if err != nil {
		t.Fatalf("GetTransitionHistory: %v", err)
	}
	if len(history) != 1 {
		t.Errorf("want 1 history entry, got %d", len(history))
	}
	if history[0].ToStepID != step2ID {
		t.Errorf("ToStepID mismatch: got %q, want %q", history[0].ToStepID, step2ID)
	}
}

func TestListWorkItems_Filters(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	templateID := newID("tpl")
	stepAlpha := newID("stp")
	stepBeta := newID("stp")
	instanceID := newID("ins")

	tmpl := &domain.WorkflowTemplate{
		ID: templateID, Name: "PG Filter Test", Version: 1,
		Steps: []domain.Step{
			{ID: stepAlpha, TemplateID: templateID, Key: "alpha", Name: "Alpha", Type: domain.StepTypeTask, Position: 0},
			{ID: stepBeta, TemplateID: templateID, Key: "beta", Name: "Beta", Type: domain.StepTypeTask, Position: 1},
		},
	}
	if err := s.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	t.Cleanup(func() { s.DeleteTemplate(ctx, templateID) })

	inst := &domain.WorkflowInstance{
		ID: instanceID, TemplateID: templateID, TemplateVersion: 1,
		TeamID: "team1", Name: "PG Filter Instance", Status: domain.InstanceStatusActive,
	}
	if err := s.CreateInstance(ctx, inst); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}

	wi1 := &domain.WorkItem{
		ID: newID("wi"), InstanceID: instanceID, Title: "Item 1",
		CurrentStepID: stepAlpha, AssignedAgentID: "agent-x", Priority: domain.PriorityHigh,
	}
	wi2 := &domain.WorkItem{
		ID: newID("wi"), InstanceID: instanceID, Title: "Item 2",
		CurrentStepID: stepBeta, AssignedAgentID: "agent-y", Priority: domain.PriorityNormal,
	}
	wi3 := &domain.WorkItem{
		ID: newID("wi"), InstanceID: instanceID, Title: "Item 3",
		CurrentStepID: stepAlpha, AssignedAgentID: "agent-x", Priority: domain.PriorityCritical,
	}
	for _, wi := range []*domain.WorkItem{wi1, wi2, wi3} {
		if err := s.CreateWorkItem(ctx, wi); err != nil {
			t.Fatalf("CreateWorkItem %q: %v", wi.Title, err)
		}
	}

	t.Run("no filters returns all", func(t *testing.T) {
		items, err := s.ListWorkItems(ctx, instanceID, "", "", "")
		if err != nil {
			t.Fatalf("ListWorkItems: %v", err)
		}
		if len(items) != 3 {
			t.Errorf("want 3 items, got %d", len(items))
		}
	})

	t.Run("filter by stepID", func(t *testing.T) {
		items, err := s.ListWorkItems(ctx, instanceID, stepAlpha, "", "")
		if err != nil {
			t.Fatalf("ListWorkItems: %v", err)
		}
		if len(items) != 2 {
			t.Errorf("want 2 items at stepAlpha, got %d", len(items))
		}
	})

	t.Run("filter by agentID", func(t *testing.T) {
		items, err := s.ListWorkItems(ctx, instanceID, "", "agent-y", "")
		if err != nil {
			t.Fatalf("ListWorkItems: %v", err)
		}
		if len(items) != 1 {
			t.Errorf("want 1 item for agent-y, got %d", len(items))
		}
	})

	t.Run("filter by priority", func(t *testing.T) {
		items, err := s.ListWorkItems(ctx, instanceID, "", "", domain.PriorityHigh)
		if err != nil {
			t.Fatalf("ListWorkItems: %v", err)
		}
		if len(items) != 1 {
			t.Errorf("want 1 high-priority item, got %d", len(items))
		}
	})

	t.Run("combined filters narrow correctly", func(t *testing.T) {
		items, err := s.ListWorkItems(ctx, instanceID, stepAlpha, "agent-x", "")
		if err != nil {
			t.Fatalf("ListWorkItems: %v", err)
		}
		if len(items) != 2 {
			t.Errorf("want 2 items for agent-x at stepAlpha, got %d", len(items))
		}
	})
}

func TestAuditEvent_RoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	lease := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Second)
	e := &domain.AuditEvent{
		Type:           domain.AuditEventAgentClaimed,
		AgentID:        newID("a"),
		AgentName:      "agent-pg",
		WorkflowID:     newID("wf"),
		Role:           "reviewer",
		Project:        "flow",
		LeaseExpiresAt: lease,
	}
	if err := s.RecordAuditEvent(ctx, e); err != nil {
		t.Fatalf("RecordAuditEvent: %v", err)
	}

	events, err := s.ListAuditEventsByWorkflow(ctx, e.WorkflowID)
	if err != nil {
		t.Fatalf("ListAuditEventsByWorkflow: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	if !events[0].LeaseExpiresAt.Equal(lease) {
		t.Errorf("LeaseExpiresAt round-trip: got %v, want %v", events[0].LeaseExpiresAt, lease)
	}
}

func TestApprovalFlow(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	templateID := newID("tpl")
	gateStepID := newID("stp")
	nextStepID := newID("stp")
	instanceID := newID("ins")
	workItemID := newID("wi")

	tmpl := &domain.WorkflowTemplate{
		ID: templateID, Name: "PG Approval Test", Version: 1,
		Steps: []domain.Step{
			{
				ID: gateStepID, TemplateID: templateID, Key: "gate", Name: "Gate",
				Type: domain.StepTypeGate, Position: 0,
				Approval: &domain.ApprovalConfig{
					Mode: domain.ApprovalModeAny, RequiredApprovers: 1,
					ApproverRoleID: "reviewer",
				},
			},
			{ID: nextStepID, TemplateID: templateID, Key: "next", Name: "Next", Type: domain.StepTypeTask, Position: 1},
		},
	}
	if err := s.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	t.Cleanup(func() { s.DeleteTemplate(ctx, templateID) })

	inst := &domain.WorkflowInstance{
		ID: instanceID, TemplateID: templateID, TemplateVersion: 1,
		TeamID: "team1", Name: "PG Approval Instance", Status: domain.InstanceStatusActive,
	}
	if err := s.CreateInstance(ctx, inst); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}

	wi := &domain.WorkItem{
		ID: workItemID, InstanceID: instanceID, Title: "Needs Approval",
		CurrentStepID: gateStepID, Priority: domain.PriorityNormal,
	}
	if err := s.CreateWorkItem(ctx, wi); err != nil {
		t.Fatalf("CreateWorkItem: %v", err)
	}

	a := &domain.Approval{
		ID: newID("apr"), WorkItemID: workItemID, StepID: gateStepID,
		AgentID: "agent1", Decision: domain.ApprovalDecisionApproved,
		Timestamp: time.Now().UTC(),
	}
	if err := s.RecordApproval(ctx, a); err != nil {
		t.Fatalf("RecordApproval: %v", err)
	}

	approvals, err := s.ListApprovals(ctx, workItemID, gateStepID)
	if err != nil {
		t.Fatalf("ListApprovals: %v", err)
	}
	if len(approvals) != 1 {
		t.Errorf("want 1 approval, got %d", len(approvals))
	}
	if approvals[0].Decision != domain.ApprovalDecisionApproved {
		t.Errorf("Decision mismatch: got %q, want approved", approvals[0].Decision)
	}
}

func TestStore_ProjectCRUD(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	voc := &domain.Vocabulary{
		ID: "voc_t1", Name: "t1",
		Events: []domain.VocabularyEvent{
			{ID: "ve_1", VocabularyID: "voc_t1", EventType: "task_assigned", MessageTemplate: "x"},
		},
	}
	if err := store.CreateVocabulary(ctx, voc); err != nil {
		t.Fatalf("CreateVocabulary: %v", err)
	}

	p := &domain.Project{
		ID: newID("prj"), Name: newID("flow"), ChannelName: "#flow", VocabularyID: voc.ID,
	}
	if err := store.CreateProject(ctx, p); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	got, err := store.GetProject(ctx, p.ID)
	if err != nil || got.Name != p.Name {
		t.Fatalf("GetProject: got=%v err=%v", got, err)
	}

	byName, err := store.GetProjectByName(ctx, p.Name)
	if err != nil || byName.ID != p.ID {
		t.Fatalf("GetProjectByName: got=%v err=%v", byName, err)
	}

	// Duplicate name is rejected.
	if err := store.CreateProject(ctx, &domain.Project{
		ID: newID("prj"), Name: p.Name, ChannelName: "#flow2", VocabularyID: voc.ID,
	}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("expected ErrAlreadyExists for duplicate name, got %v", err)
	}
}

func TestStore_BotCRUD(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	vocID := newID("voc")
	voc := &domain.Vocabulary{ID: vocID, Name: newID("b")}
	_ = store.CreateVocabulary(ctx, voc)
	prjID := newID("prj")
	_ = store.CreateProject(ctx, &domain.Project{
		ID: prjID, Name: newID("b"), ChannelName: "#b", VocabularyID: voc.ID,
	})
	b := &domain.Bot{
		ID: newID("bot"), ProjectID: prjID,
		APIKeyHash: "deadbeef", APIKeyID: "flk_1",
		HiveRoleAssignments: []string{"developer", "reviewer"},
	}
	if err := store.CreateBot(ctx, b); err != nil {
		t.Fatalf("CreateBot: %v", err)
	}
	if err := store.CreateBot(ctx, &domain.Bot{
		ID: newID("bot"), ProjectID: prjID, APIKeyHash: "x", APIKeyID: "flk_2",
	}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("expected one-bot-per-project conflict, got %v", err)
	}
	got, err := store.GetBotByProject(ctx, prjID)
	if err != nil || got.ID != b.ID || len(got.HiveRoleAssignments) != 2 {
		t.Fatalf("GetBotByProject: %v %v", got, err)
	}
}

func TestStore_AuditByProject(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	proj1 := newID("p")
	proj2 := newID("p")
	_ = store.RecordAuditEvent(ctx, &domain.AuditEvent{
		Type: domain.AuditEventAgentClaimed, AgentID: newID("a"), WorkflowID: newID("wf"), Project: proj1,
	})
	_ = store.RecordAuditEvent(ctx, &domain.AuditEvent{
		Type: domain.AuditEventAgentClaimed, AgentID: newID("a"), WorkflowID: newID("wf"), Project: proj2,
	})
	got, err := store.ListAuditEventsByProject(ctx, proj1)
	if err != nil || len(got) != 1 || got[0].Project != proj1 {
		t.Fatalf("ListAuditEventsByProject: %v err=%v", got, err)
	}
}

func seedTwoInstancesOneAgent(t *testing.T, store domain.Store, agentID string) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		tplID := newID("tpl")
		stepID := newID("stp")
		instID := newID("ins")
		wiID := newID("wi")
		_ = store.CreateTemplate(ctx, &domain.WorkflowTemplate{
			ID: tplID, Name: fmt.Sprintf("tpl-%s-%d", agentID, i), Version: 1,
			Steps: []domain.Step{{ID: stepID, TemplateID: tplID, Key: "s", Name: "S", Type: domain.StepTypeTask, Position: 0}},
		})
		_ = store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: instID, TemplateID: tplID, TemplateVersion: 1,
			TeamID: "t", Name: fmt.Sprintf("inst-%d", i), Status: domain.InstanceStatusActive,
		})
		_ = store.CreateWorkItem(ctx, &domain.WorkItem{
			ID: wiID, InstanceID: instID, Title: fmt.Sprintf("item-%d", i),
			CurrentStepID: stepID, AssignedAgentID: agentID, Priority: domain.PriorityNormal,
		})
	}
}

func TestStore_ListWorkItemsByAgent(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	agentID := newID("agent")
	seedTwoInstancesOneAgent(t, store, agentID)
	items, err := store.ListWorkItemsByAgent(ctx, agentID)
	if err != nil {
		t.Fatalf("ListWorkItemsByAgent: %v", err)
	}
	if len(items) != 2 {
		t.Errorf("expected 2 items across 2 instances, got %d", len(items))
	}
	for _, it := range items {
		if it.AssignedAgentID != agentID {
			t.Errorf("item %s assigned to %s, want %s", it.ID, it.AssignedAgentID, agentID)
		}
	}
}

func TestPostgresStore_ForgePersistenceAndNoSelfApproval(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	tplID := newID("tpl")
	step1ID := newID("stp")
	step2ID := newID("stp")
	tpl := &domain.WorkflowTemplate{
		ID:      tplID,
		Name:    "pg-gate-test-" + tplID,
		Version: 1,
		Steps: []domain.Step{
			{ID: step1ID, TemplateID: tplID, Key: "req", Name: "Req", Type: domain.StepTypeTask, Position: 0},
			{
				ID: step2ID, TemplateID: tplID, Key: "gate", Name: "Gate", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{
					Mode: domain.ApprovalModeAny, RequiredApprovers: 1, NoSelfApproval: true,
				},
			},
		},
	}
	if err := store.CreateTemplate(ctx, tpl); err != nil {
		t.Fatal(err)
	}
	gotTpl, err := store.GetTemplate(ctx, tplID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTpl.Steps[1].Approval == nil || !gotTpl.Steps[1].Approval.NoSelfApproval {
		t.Fatalf("expected NoSelfApproval=true, got %+v", gotTpl.Steps[1].Approval)
	}

	instID := newID("ins")
	inst := &domain.WorkflowInstance{
		ID: instID, TemplateID: tplID, TemplateVersion: 1, TeamID: "team_1", Name: "pg-inst",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: newID("ic"), InstanceID: instID, AdapterType: "combine", Config: json.RawMessage(`{"repo":"org/app"}`)},
		},
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	gotInst, err := store.GetInstance(ctx, instID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotInst.IntegrationConfigs) != 1 || gotInst.IntegrationConfigs[0].AdapterType != "combine" {
		t.Fatalf("IntegrationConfigs = %+v", gotInst.IntegrationConfigs)
	}

	wiID := newID("wi")
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{
		ID: wiID, InstanceID: instID, Title: "pg-item", CurrentStepID: step1ID,
	}); err != nil {
		t.Fatal(err)
	}

	extID := "org/pub#" + newID("pr")
	link := &domain.ExternalLink{
		WorkItemID: wiID, ServiceType: "pull_request", Adapter: "github",
		ExternalID: extID, URL: "https://github.com/org/pub/pull/1",
	}
	if err := store.UpsertExternalLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	found, err := store.FindWorkItemByExternalLink(ctx, "github", "pull_request", extID)
	if err != nil || found.ID != wiID {
		t.Fatalf("FindWorkItemByExternalLink = (%+v, %v)", found, err)
	}
}
