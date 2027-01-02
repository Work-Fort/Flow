// SPDX-License-Identifier: Apache-2.0
package bot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/bot"
	"github.com/Work-Fort/Flow/internal/domain"
)

// templateStore is both template stores. They share GetTemplateImport, so a fake that
// embedded each of them on its own would have it twice.
type templateStore interface {
	domain.TemplateImportStore
	domain.TemplateAdvisoryStore
}

// fakeStore is a minimal in-memory store for dispatcher tests.
// Only Project + Vocabulary queries are implemented; everything else panics.
type fakeStore struct {
	templateStore
	domain.RuntimeSettingsStore
	domain.SetupGrantStore
	domain.FleetPauseStore
	domain.ShareDraftStore
	domain.NexusOriginsStore // unused
	domain.ProvisionedStore
	domain.PushStore // unused
	domain.PublicationStore
	domain.PeerIntakeStore
	domain.CeremonyStore
	domain.PendingWakeStore
	domain.UserPreferenceStore
	domain.PolicyStore        // unused
	domain.HoldStore          // unused
	domain.ProvisioningStore  // unused
	domain.LocalSeedStore     // unused
	domain.AgentProviderStore // unused
	domain.AgentNetworkStore
	domain.WorkerResourceStore
	domain.MilestoneStore // unused
	domain.ScheduleStore
	domain.AttachmentUploadStore // unused
	domain.MediaObjectStore      // unused

	projects     map[string]*domain.Project
	vocabularies map[string]*domain.Vocabulary
}

func (f *fakeStore) GetProject(_ context.Context, id string) (*domain.Project, error) {
	if p, ok := f.projects[id]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("%w: project %s", domain.ErrNotFound, id)
}

func (f *fakeStore) GetVocabulary(_ context.Context, id string) (*domain.Vocabulary, error) {
	if v, ok := f.vocabularies[id]; ok {
		return v, nil
	}
	return nil, fmt.Errorf("%w: vocabulary %s", domain.ErrNotFound, id)
}

// Unimplemented store methods — panic if called unexpectedly.
func (f *fakeStore) CreateTemplate(_ context.Context, _ *domain.WorkflowTemplate) error {
	panic("unimplemented")
}
func (f *fakeStore) GetTemplate(_ context.Context, _ string) (*domain.WorkflowTemplate, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListTemplates(_ context.Context) ([]*domain.WorkflowTemplate, error) {
	panic("unimplemented")
}
func (f *fakeStore) UpdateTemplate(_ context.Context, _ *domain.WorkflowTemplate) error {
	panic("unimplemented")
}
func (f *fakeStore) DeleteTemplate(_ context.Context, _ string) error { panic("unimplemented") }
func (f *fakeStore) GetStep(context.Context, string) (*domain.Step, error) {
	panic("unimplemented")
}
func (f *fakeStore) GetTransition(context.Context, string) (*domain.Transition, error) {
	panic("unimplemented")
}
func (f *fakeStore) CreateInstance(_ context.Context, _ *domain.WorkflowInstance) error {
	panic("unimplemented")
}
func (f *fakeStore) GetInstance(_ context.Context, _ string) (*domain.WorkflowInstance, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListInstances(_ context.Context, _ string) ([]*domain.WorkflowInstance, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListInstancesByProject(_ context.Context, _ string) ([]*domain.WorkflowInstance, error) {
	panic("unimplemented")
}
func (f *fakeStore) UpdateInstance(_ context.Context, _ *domain.WorkflowInstance) error {
	panic("unimplemented")
}
func (f *fakeStore) CreateWorkItem(_ context.Context, _ *domain.WorkItem) error {
	panic("unimplemented")
}
func (f *fakeStore) GetWorkItem(_ context.Context, _ string) (*domain.WorkItem, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListWorkItems(_ context.Context, _, _, _ string, _ domain.Priority) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListWorkItemsByAgent(_ context.Context, _ string) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListWorkItemsByProject(_ context.Context, _ string) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (f *fakeStore) SearchWorkItems(context.Context, domain.WorkItemSearchFilter) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (f *fakeStore) CountWorkItemsByStep(context.Context, []string) ([]domain.WorkItemStepCount, error) {
	return nil, nil
}
func (*fakeStore) CountTags(context.Context, string) ([]domain.TagCount, error) {
	return nil, nil
}
func (f *fakeStore) CountWorkItems(context.Context, domain.WorkItemSearchFilter) (int, error) {
	panic("unimplemented")
}
func (f *fakeStore) UpdateWorkItem(_ context.Context, _ *domain.WorkItem) error {
	panic("unimplemented")
}
func (f *fakeStore) PatchWorkItem(_ context.Context, _ string, _ *domain.WorkItemPatch) (*domain.WorkItem, error) {
	panic("unimplemented")
}
func (f *fakeStore) RecordTransition(_ context.Context, _ *domain.TransitionHistory) error {
	panic("unimplemented")
}
func (f *fakeStore) GetTransitionHistory(_ context.Context, _ string) ([]*domain.TransitionHistory, error) {
	panic("unimplemented")
}
func (f *fakeStore) UpsertExternalLink(_ context.Context, _ *domain.ExternalLink) error {
	panic("unimplemented")
}
func (f *fakeStore) ListExternalLinks(_ context.Context, _ string) ([]domain.ExternalLink, error) {
	panic("unimplemented")
}
func (f *fakeStore) FindWorkItemByExternalLink(_ context.Context, _, _, _ string) (*domain.WorkItem, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListExternalLinksByAdapter(_ context.Context, _, _ string) ([]domain.ExternalLink, error) {
	panic("unimplemented")
}
func (f *fakeStore) RecordApproval(_ context.Context, _ *domain.Approval) error {
	panic("unimplemented")
}
func (f *fakeStore) ListApprovals(_ context.Context, _, _ string) ([]*domain.Approval, error) {
	panic("unimplemented")
}
func (f *fakeStore) RecordAuditEvent(_ context.Context, _ *domain.AuditEvent) error {
	panic("unimplemented")
}
func (f *fakeStore) ListAuditEventsByWorkflow(_ context.Context, _ string) ([]*domain.AuditEvent, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListAuditEventsByAgent(_ context.Context, _ string) ([]*domain.AuditEvent, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListAuditEventsByProject(_ context.Context, _ string) ([]*domain.AuditEvent, error) {
	panic("unimplemented")
}

func (f *fakeStore) ListAuditEventsFiltered(_ context.Context, _ domain.AuditFilter) ([]*domain.AuditEvent, error) {
	panic("unimplemented")
}
func (f *fakeStore) ClaimedProjects(context.Context) (map[string]string, error) {
	return nil, nil
}

func (f *fakeStore) ListStoredAttachments(context.Context) ([]domain.StoredAttachment, error) {
	return nil, nil
}

func (f *fakeStore) CountUsage(context.Context, time.Time, time.Time) (domain.UsageCounts, error) {
	return domain.UsageCounts{}, nil
}

func (f *fakeStore) CountRunningWorkers(context.Context) (map[string]int, error) {
	return nil, nil
}

func (f *fakeStore) PruneAuditEvents(_ context.Context, _ string, _ time.Time) (int64, error) {
	panic("unimplemented")
}
func (f *fakeStore) GetProjectByName(_ context.Context, _ string) (*domain.Project, error) {
	panic("unimplemented")
}
func (f *fakeStore) CreateProject(_ context.Context, _ *domain.Project) error { panic("unimplemented") }
func (f *fakeStore) ListProjects(_ context.Context) ([]*domain.Project, error) {
	panic("unimplemented")
}
func (f *fakeStore) UpdateProject(_ context.Context, _ *domain.Project) error { panic("unimplemented") }
func (f *fakeStore) DeleteProject(_ context.Context, _ string) error          { panic("unimplemented") }
func (f *fakeStore) CreateBot(_ context.Context, _ *domain.Bot) error         { panic("unimplemented") }
func (f *fakeStore) GetBotByID(_ context.Context, _ string) (*domain.Bot, error) {
	panic("unimplemented")
}
func (f *fakeStore) GetBotByProject(_ context.Context, _ string) (*domain.Bot, error) {
	panic("unimplemented")
}
func (f *fakeStore) GetBotByKeyHash(_ context.Context, _ string) (*domain.Bot, error) {
	panic("unimplemented")
}
func (f *fakeStore) DeleteBotByProject(_ context.Context, _ string) error { panic("unimplemented") }
func (f *fakeStore) UpdateBot(_ context.Context, _ *domain.Bot) error     { panic("unimplemented") }
func (f *fakeStore) CreateAPIKey(_ context.Context, _ *domain.APIKey) error {
	panic("unimplemented")
}
func (f *fakeStore) GetAPIKeyByHash(_ context.Context, _ string) (*domain.APIKey, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListAPIKeys(_ context.Context) ([]*domain.APIKey, error) {
	panic("unimplemented")
}
func (f *fakeStore) RevokeAPIKey(_ context.Context, _ string, _ time.Time) error {
	panic("unimplemented")
}
func (f *fakeStore) CreateVocabulary(_ context.Context, _ *domain.Vocabulary) error {
	panic("unimplemented")
}
func (f *fakeStore) GetVocabularyByName(_ context.Context, _ string) (*domain.Vocabulary, error) {
	panic("unimplemented")
}
func (f *fakeStore) ListVocabularies(_ context.Context) ([]*domain.Vocabulary, error) {
	panic("unimplemented")
}
func (f *fakeStore) Ping(_ context.Context) error { return nil }
func (f *fakeStore) Close() error                 { return nil }

// stubChat records PostMessage calls.
type stubChat struct {
	messages []stubMsg
}

type stubMsg struct {
	Channel  string
	Content  string
	Metadata json.RawMessage
}

func (s *stubChat) PostMessage(_ context.Context, ch, content string, meta json.RawMessage) (int64, error) {
	s.messages = append(s.messages, stubMsg{Channel: ch, Content: content, Metadata: meta})
	return int64(len(s.messages)), nil
}

func (s *stubChat) CreateChannel(_ context.Context, _ string, _ bool) error { return nil }
func (s *stubChat) JoinChannel(_ context.Context, _ string) error           { return nil }

func newTestStore() (*fakeStore, *domain.Vocabulary) {
	voc := &domain.Vocabulary{
		ID:           "voc_test",
		Name:         "test-vocab",
		ReleaseEvent: "task_completed",
		Events: []domain.VocabularyEvent{
			{
				ID:              "ve_test_assigned",
				VocabularyID:    "voc_test",
				EventType:       "task_assigned",
				MessageTemplate: `Task assigned: {{.WorkItem.Title}} → {{.AgentName}} ({{.Role}})`,
				MetadataKeys:    []string{"agent_id", "role"},
			},
		},
	}
	prj := &domain.Project{
		ID:           "prj_test",
		Name:         "test-project",
		ChannelName:  "#test-channel",
		VocabularyID: voc.ID,
	}
	store := &fakeStore{
		projects:     map[string]*domain.Project{prj.ID: prj},
		vocabularies: map[string]*domain.Vocabulary{voc.ID: voc},
	}
	return store, voc
}

func TestDispatcher_KnownEvent_RendersAndPosts(t *testing.T) {
	store, _ := newTestStore()
	chat := &stubChat{}
	d := bot.New(store, chat)

	err := d.Dispatch(context.Background(), "prj_test", "task_assigned", domain.VocabularyContext{
		WorkItem:  &domain.WorkItem{Title: "Fix the bug"},
		AgentName: "agent-1",
		Role:      "developer",
		Payload:   map[string]any{"agent_id": "a_1", "role": "developer"},
	})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if len(chat.messages) != 1 {
		t.Fatalf("expected 1 post, got %d", len(chat.messages))
	}
	msg := chat.messages[0]
	if msg.Channel != "#test-channel" {
		t.Errorf("channel = %q, want #test-channel", msg.Channel)
	}
	want := "Task assigned: Fix the bug → agent-1 (developer)"
	if msg.Content != want {
		t.Errorf("content = %q, want %q", msg.Content, want)
	}
	var meta map[string]any
	if err := json.Unmarshal(msg.Metadata, &meta); err != nil {
		t.Fatalf("unmarshal metadata: %v", err)
	}
	if meta["agent_id"] != "a_1" {
		t.Errorf("metadata agent_id = %v", meta["agent_id"])
	}
}

func TestDispatcher_WithChannel_PostsToSharedChannel(t *testing.T) {
	store, _ := newTestStore()
	chat := &stubChat{}
	d := bot.New(store, chat).WithChannel("general")

	err := d.Dispatch(context.Background(), "prj_test", "task_assigned", domain.VocabularyContext{
		WorkItem:  &domain.WorkItem{Title: "Fix the bug"},
		AgentName: "agent-1",
		Role:      "developer",
	})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if len(chat.messages) != 1 || chat.messages[0].Channel != "general" {
		t.Fatalf("messages = %+v, want one in general", chat.messages)
	}
}

func TestDispatcher_UnknownEvent_ReturnsErrEventNotInVocabulary(t *testing.T) {
	store, _ := newTestStore()
	chat := &stubChat{}
	d := bot.New(store, chat)

	err := d.Dispatch(context.Background(), "prj_test", "nonexistent_event", domain.VocabularyContext{})
	if !errors.Is(err, domain.ErrEventNotInVocabulary) {
		t.Errorf("err = %v, want ErrEventNotInVocabulary", err)
	}
}

func TestDispatcher_NilChat_ReturnsNil(t *testing.T) {
	store, _ := newTestStore()
	d := bot.New(store, nil)

	if err := d.Dispatch(context.Background(), "prj_test", "task_assigned", domain.VocabularyContext{}); err != nil {
		t.Errorf("expected nil with nil chat, got %v", err)
	}
}

func (*fakeStore) PutWorkerTeardown(context.Context, *domain.WorkerTeardown) error { return nil }
func (*fakeStore) PutWorkerTeardownDropStart(context.Context, *domain.WorkerTeardown) error {
	return nil
}
func (*fakeStore) GetWorkerTeardown(context.Context, string) (*domain.WorkerTeardown, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) ListPendingWorkerTeardowns(context.Context) ([]*domain.WorkerTeardown, error) {
	return nil, nil
}
func (*fakeStore) UpdateWorkerTeardown(context.Context, *domain.WorkerTeardown) error { return nil }
func (*fakeStore) DeleteWorkerTeardown(context.Context, string, string) error         { return nil }

func (*fakeStore) PutQueuedSpawn(context.Context, *domain.QueuedSpawn) error { return nil }
func (*fakeStore) GetQueuedSpawn(context.Context, string) (*domain.QueuedSpawn, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) ListQueuedSpawns(context.Context) ([]*domain.QueuedSpawn, error) { return nil, nil }
func (*fakeStore) UpdateQueuedSpawn(context.Context, *domain.QueuedSpawn) error    { return nil }
func (*fakeStore) DeleteQueuedSpawn(context.Context, string) error                 { return nil }
func (*fakeStore) DeleteQueuedSpawnToken(context.Context, string, string) error    { return nil }

func (*fakeStore) GetGitHubEventCursor(context.Context, string, string) (*domain.GitHubEventCursor, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) PutGitHubEventCursor(context.Context, *domain.GitHubEventCursor) error { return nil }

func (*stubChat) PostNotice(context.Context, domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	return &domain.ChatNoticeResult{}, nil
}

func (*fakeStore) SetSentBackCommit(context.Context, *domain.SentBackCommit) error { return nil }
func (*fakeStore) GetSentBackCommit(context.Context, string) (*domain.SentBackCommit, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) DeleteSentBackCommit(context.Context, string) error    { return nil }
func (*fakeStore) PutWorkerLog(context.Context, *domain.WorkerLog) error { return nil }
func (*fakeStore) GetWorkerLog(context.Context, string) (*domain.WorkerLog, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) DeleteWorkerLog(context.Context, string) error                   { return nil }
func (*fakeStore) AddWorkerRun(context.Context, *domain.WorkerRun) error           { return nil }
func (*fakeStore) SetWorkerRunNode(context.Context, string, string) error          { return nil }
func (*fakeStore) EndWorkerRun(context.Context, string, domain.WorkerRunEnd) error { return nil }
func (*fakeStore) GrantWorkerLease(context.Context, *domain.WorkerLease) error     { return nil }
func (*fakeStore) RenewWorkerLease(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (*fakeStore) ImportWorkerTimeout(context.Context, uint32, time.Time) (bool, error) {
	return false, nil
}
func (*fakeStore) EndWorkerLeases(context.Context, string, time.Time) error { return nil }
func (*fakeStore) GetWorkerLease(context.Context, string) (*domain.WorkerLease, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) ListOpenWorkerRuns(context.Context) ([]*domain.WorkerRun, error) {
	return nil, nil
}
func (*fakeStore) ListWorkerRuns(context.Context, string) ([]*domain.WorkerRun, error) {
	return nil, nil
}
func (*fakeStore) PruneWorkerLogs(context.Context, time.Time) (int64, error) { return 0, nil }

func (*fakeStore) GetWorkerTracePolicy(context.Context, string) (*domain.WorkerTracePolicy, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) PutWorkerTracePolicy(context.Context, *domain.WorkerTracePolicy) error { return nil }
func (*fakeStore) CreateWorkerTraceAttempt(context.Context, *domain.WorkerTraceAttempt) error {
	return nil
}
func (*fakeStore) GetWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) LiveWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) LatestWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) SetWorkerTraceCapability(context.Context, string, string) error { return nil }
func (*fakeStore) AppendWorkerTraceEvents(context.Context, domain.TraceAppend) (int64, error) {
	return 0, nil
}
func (*fakeStore) MarkWorkerTraceIncomplete(context.Context, string) error { return nil }
func (*fakeStore) CloseWorkerTraceAttempts(context.Context, string, time.Time) (int, error) {
	return 0, nil
}
func (*fakeStore) ListWorkerTraceEvents(context.Context, string, int64, int) ([]domain.StoredTraceEvent, error) {
	return nil, nil
}
func (*fakeStore) PruneWorkerTraces(context.Context, time.Time) (int, error) { return 0, nil }

func (*fakeStore) ClaimRuleRun(context.Context, *domain.RuleRun, *domain.RuleCooldown) (bool, error) {
	return false, nil
}
func (*fakeStore) FinishRuleRun(context.Context, *domain.RuleRun) error { return nil }
func (*fakeStore) GetRuleRun(context.Context, string, string, string) (*domain.RuleRun, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) GetRuleRunByID(context.Context, string, string) (*domain.RuleRun, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) RestartRuleRun(context.Context, *domain.RuleRun) (bool, error) { return false, nil }
func (*fakeStore) ListRuleRuns(context.Context, string, int) ([]*domain.RuleRun, error) {
	return nil, nil
}
func (f *fakeStore) GetProjectByKey(context.Context, string) (*domain.Project, error) {
	return nil, domain.ErrNotFound
}
func (f *fakeStore) GetVocabularyByKey(context.Context, string) (*domain.Vocabulary, error) {
	return nil, domain.ErrNotFound
}
func (f *fakeStore) GetTemplateByKey(context.Context, string) (*domain.WorkflowTemplate, error) {
	return nil, domain.ErrNotFound
}
func (f *fakeStore) GetInstanceByKey(context.Context, string) (*domain.WorkflowInstance, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) CreateNexusJob(context.Context, *domain.NexusJob) error { return nil }
func (*fakeStore) GetNexusJob(context.Context, string) (*domain.NexusJob, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) UpdateNexusJob(context.Context, *domain.NexusJob) error { return nil }
func (*fakeStore) ListNexusJobsByWorkItem(context.Context, string) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*fakeStore) ListUnsettledNexusJobs(context.Context) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*fakeStore) ListWorkerNexusJobs(context.Context, string) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*fakeStore) GetWorkerNexusJobByKey(context.Context, string, string) (*domain.NexusJob, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) NextNexusJobSeq(context.Context, string) (int, error) { return 1, nil }
func (*fakeStore) CountNexusJobs(context.Context) (int, error)          { return 0, nil }
func (*fakeStore) RecordNexusWebhookEvent(context.Context, string, string, string) error {
	return nil
}
func (*fakeStore) HasNexusWebhookEvent(context.Context, string, string) (bool, error) {
	return false, nil
}
func (*fakeStore) LastNexusWebhookEvent(context.Context, string) (string, error) { return "", nil }

func (*fakeStore) UpdateVocabulary(context.Context, *domain.Vocabulary) error { return nil }
func (*fakeStore) DeleteVocabulary(context.Context, string) error             { return nil }
func (*fakeStore) DeleteInstance(context.Context, string) error               { return nil }
func (*fakeStore) MarkConfigDeployed(context.Context, domain.ConfigKind, string, string) error {
	return nil
}
func (*fakeStore) IsConfigDeployed(context.Context, domain.ConfigKind, string) (bool, error) {
	return false, nil
}
func (*fakeStore) UnmarkConfigDeployed(context.Context, domain.ConfigKind, string) error { return nil }

func (*fakeStore) CreateGateCard(context.Context, *domain.GateCard) error { return nil }
func (*fakeStore) GetGateCardByMessageID(context.Context, int64) (*domain.GateCard, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) ListGateCardsByWorkItem(context.Context, string) ([]*domain.GateCard, error) {
	return nil, nil
}
func (*fakeStore) ResolveGateCard(context.Context, string, int64, string, time.Time) error {
	return nil
}
func (*fakeStore) SupersedeGateCard(context.Context, string) (bool, error) {
	return false, nil
}
func (*fakeStore) SupersedeOpenGateCards(context.Context, string, string) (int64, error) {
	return 0, nil
}

func (*fakeStore) CreateNotification(context.Context, *domain.Notification) error { return nil }

func (*fakeStore) DismissNotifications(context.Context, domain.NotificationDismissFilter, time.Time) (int64, error) {
	return 0, nil
}

func (*fakeStore) ListNotifications(context.Context, domain.NotificationQuery) ([]*domain.Notification, error) {
	return nil, nil
}

func (*fakeStore) CreateWorkItemAttachment(context.Context, *domain.WorkItemAttachment) error {
	return nil
}

func (*fakeStore) GetWorkItemAttachment(context.Context, string) (*domain.WorkItemAttachment, error) {
	return nil, domain.ErrNotFound
}

func (*fakeStore) ListWorkItemAttachments(context.Context, string) ([]*domain.WorkItemAttachment, error) {
	return nil, nil
}

func (*fakeStore) DeleteWorkItemAttachment(context.Context, string) error { return nil }

func (*fakeStore) CreateWorkItemComment(context.Context, *domain.WorkItemComment) error { return nil }

func (*fakeStore) GetWorkItemComment(context.Context, string) (*domain.WorkItemComment, error) {
	return nil, domain.ErrNotFound
}

func (*fakeStore) ListWorkItemComments(context.Context, string) ([]*domain.WorkItemComment, error) {
	return nil, nil
}

func (*fakeStore) UpdateWorkItemComment(context.Context, *domain.WorkItemComment) error { return nil }

func (*fakeStore) SetWorkItemCommentNotice(context.Context, string, string, int64) error {
	return nil
}

func (*fakeStore) LinkWorkItems(context.Context, *domain.ExternalLink) error { panic("unimplemented") }
func (*fakeStore) DeleteExternalLink(context.Context, *domain.ExternalLink) error {
	panic("unimplemented")
}
func (*fakeStore) GetBlockGraph(context.Context) (*domain.BlockGraph, error) { panic("unimplemented") }

func (*fakeStore) ListBlockingPairs(context.Context, string) ([]domain.BlockingPair, error) {
	panic("unimplemented")
}

func (*fakeStore) SetPRRework(context.Context, *domain.PRRework) error { return nil }
func (*fakeStore) GetPRRework(context.Context, string) (*domain.PRRework, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) DeletePRRework(context.Context, string) error        { return nil }
func (*fakeStore) SetPRMerger(context.Context, *domain.PRMerger) error { return nil }
func (*fakeStore) GetPRMerger(context.Context, string) (*domain.PRMerger, error) {
	return nil, domain.ErrNotFound
}
func (*fakeStore) DeletePRMerger(context.Context, string) error { return nil }

func (*fakeStore) MarkExternalEdit(context.Context, string) error { return nil }
func (*fakeStore) ExternallyEdited(context.Context, ...string) (bool, error) {
	return false, nil
}

func (f *fakeStore) LatestGateSubject(context.Context, string, string) (*domain.GateSubject, error) {
	return nil, domain.ErrNotFound
}

func (*fakeStore) LatestNotificationID(context.Context) (int64, error) { return 0, nil }
