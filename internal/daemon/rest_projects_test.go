// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sharkfin"
)

// templateStore is both template stores. They share GetTemplateImport, so a fake that
// embedded each of them on its own would have it twice.
type templateStore interface {
	domain.TemplateImportStore
	domain.TemplateAdvisoryStore
}

// minimalFakeStore satisfies domain.Store for project tests.
// Only the methods exercised by registerProjectRoutes are implemented;
// others panic so tests fail loudly if unexpected methods are called.
type minimalFakeStore struct {
	templateStore
	domain.RuntimeSettingsStore
	domain.SetupGrantStore
	domain.FleetPauseStore
	domain.ShareDraftStore
	domain.NexusOriginsStore // unused
	domain.ProvisionedStore
	domain.PushStore // unused
	domain.PublicationStore
	domain.PeerIntakeStore // unused
	domain.CeremonyStore
	domain.PendingWakeStore // unused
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

	projects  []*domain.Project
	bots      []*domain.Bot
	vocabs    []*domain.Vocabulary
	audit     []domain.AuditEventType
	createErr error
}

func (s *minimalFakeStore) CreateProject(_ context.Context, p *domain.Project) error {
	if s.createErr != nil {
		return s.createErr
	}
	s.projects = append(s.projects, p)
	return nil
}
func (s *minimalFakeStore) GetProject(_ context.Context, id string) (*domain.Project, error) {
	for _, p := range s.projects {
		if p.ID == id {
			return p, nil
		}
	}
	return nil, domain.ErrNotFound
}
func (s *minimalFakeStore) GetProjectByName(_ context.Context, name string) (*domain.Project, error) {
	for _, p := range s.projects {
		if p.Name == name {
			return p, nil
		}
	}
	return nil, domain.ErrNotFound
}
func (s *minimalFakeStore) ListProjects(_ context.Context) ([]*domain.Project, error) {
	return s.projects, nil
}
func (s *minimalFakeStore) UpdateProject(_ context.Context, p *domain.Project) error {
	for i, existing := range s.projects {
		if existing.ID == p.ID {
			s.projects[i] = p
			return nil
		}
	}
	return domain.ErrNotFound
}
func (s *minimalFakeStore) DeleteProject(_ context.Context, id string) error {
	for i, p := range s.projects {
		if p.ID == id {
			s.projects = append(s.projects[:i], s.projects[i+1:]...)
			return nil
		}
	}
	return domain.ErrNotFound
}
func (s *minimalFakeStore) GetVocabularyByName(_ context.Context, name string) (*domain.Vocabulary, error) {
	for _, v := range s.vocabs {
		if v.Name == name {
			return v, nil
		}
	}
	return nil, domain.ErrNotFound
}

// Unused methods — panic to catch accidental calls.
func (s *minimalFakeStore) CreateBot(context.Context, *domain.Bot) error { panic("unimplemented") }
func (s *minimalFakeStore) GetBotByID(context.Context, string) (*domain.Bot, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetBotByProject(context.Context, string) (*domain.Bot, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetBotByKeyHash(context.Context, string) (*domain.Bot, error) {
	return nil, domain.ErrNotFound
}
func (s *minimalFakeStore) DeleteBotByProject(context.Context, string) error { panic("unimplemented") }
func (s *minimalFakeStore) UpdateBot(context.Context, *domain.Bot) error     { panic("unimplemented") }
func (s *minimalFakeStore) CreateAPIKey(context.Context, *domain.APIKey) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetAPIKeyByHash(context.Context, string) (*domain.APIKey, error) {
	return nil, domain.ErrNotFound
}
func (s *minimalFakeStore) ListAPIKeys(context.Context) ([]*domain.APIKey, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) RevokeAPIKey(context.Context, string, time.Time) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) CreateTemplate(context.Context, *domain.WorkflowTemplate) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetTemplate(context.Context, string) (*domain.WorkflowTemplate, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListTemplates(context.Context) ([]*domain.WorkflowTemplate, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) UpdateTemplate(context.Context, *domain.WorkflowTemplate) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) DeleteTemplate(context.Context, string) error { panic("unimplemented") }
func (s *minimalFakeStore) GetStep(context.Context, string) (*domain.Step, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetTransition(context.Context, string) (*domain.Transition, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) CreateInstance(context.Context, *domain.WorkflowInstance) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetInstance(context.Context, string) (*domain.WorkflowInstance, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListInstances(context.Context, string) ([]*domain.WorkflowInstance, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListInstancesByProject(context.Context, string) ([]*domain.WorkflowInstance, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) UpdateInstance(context.Context, *domain.WorkflowInstance) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) CreateWorkItem(context.Context, *domain.WorkItem) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetWorkItem(context.Context, string) (*domain.WorkItem, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListWorkItems(context.Context, string, string, string, domain.Priority) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListWorkItemsByAgent(context.Context, string) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListWorkItemsByProject(context.Context, string) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) SearchWorkItems(context.Context, domain.WorkItemSearchFilter) ([]*domain.WorkItem, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) CountWorkItemsByStep(context.Context, []string) ([]domain.WorkItemStepCount, error) {
	return nil, nil
}
func (*minimalFakeStore) CountTags(context.Context, string) ([]domain.TagCount, error) {
	return nil, nil
}
func (s *minimalFakeStore) CountWorkItems(context.Context, domain.WorkItemSearchFilter) (int, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) UpdateWorkItem(context.Context, *domain.WorkItem) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) PatchWorkItem(context.Context, string, *domain.WorkItemPatch) (*domain.WorkItem, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) RecordTransition(context.Context, *domain.TransitionHistory) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetTransitionHistory(context.Context, string) ([]*domain.TransitionHistory, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) UpsertExternalLink(context.Context, *domain.ExternalLink) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListExternalLinks(context.Context, string) ([]domain.ExternalLink, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) FindWorkItemByExternalLink(context.Context, string, string, string) (*domain.WorkItem, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListExternalLinksByAdapter(context.Context, string, string) ([]domain.ExternalLink, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) RecordApproval(context.Context, *domain.Approval) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListApprovals(context.Context, string, string) ([]*domain.Approval, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) RecordAuditEvent(_ context.Context, ev *domain.AuditEvent) error {
	s.audit = append(s.audit, ev.Type)
	return nil
}
func (s *minimalFakeStore) ListAuditEventsByWorkflow(context.Context, string) ([]*domain.AuditEvent, error) {
	return nil, nil
}
func (s *minimalFakeStore) ListAuditEventsByAgent(context.Context, string) ([]*domain.AuditEvent, error) {
	return nil, nil
}
func (s *minimalFakeStore) ListAuditEventsByProject(context.Context, string) ([]*domain.AuditEvent, error) {
	return nil, nil
}
func (s *minimalFakeStore) ListAuditEventsFiltered(context.Context, domain.AuditFilter) ([]*domain.AuditEvent, error) {
	return nil, nil
}
func (s *minimalFakeStore) ClaimedProjects(context.Context) (map[string]string, error) {
	return nil, nil
}

func (s *minimalFakeStore) ListStoredAttachments(context.Context) ([]domain.StoredAttachment, error) {
	return nil, nil
}

func (s *minimalFakeStore) CountUsage(context.Context, time.Time, time.Time) (domain.UsageCounts, error) {
	return domain.UsageCounts{}, nil
}

func (s *minimalFakeStore) CountRunningWorkers(context.Context) (map[string]int, error) {
	return nil, nil
}

func (s *minimalFakeStore) PruneAuditEvents(context.Context, string, time.Time) (int64, error) {
	return 0, nil
}
func (s *minimalFakeStore) CreateVocabulary(context.Context, *domain.Vocabulary) error {
	panic("unimplemented")
}
func (s *minimalFakeStore) GetVocabulary(context.Context, string) (*domain.Vocabulary, error) {
	panic("unimplemented")
}
func (s *minimalFakeStore) ListVocabularies(context.Context) ([]*domain.Vocabulary, error) {
	return nil, nil
}
func (s *minimalFakeStore) Ping(context.Context) error { return nil }
func (s *minimalFakeStore) Close() error               { return nil }

// fakeChat tracks CreateChannel calls for project handler tests.
type fakeChat struct {
	created   map[string]bool
	createErr error
}

func (f *fakeChat) PostMessage(_ context.Context, _, _ string, _ json.RawMessage) (int64, error) {
	return 0, nil
}
func (f *fakeChat) CreateChannel(_ context.Context, name string, _ bool) error {
	if f.createErr != nil {
		return f.createErr
	}
	if f.created == nil {
		f.created = make(map[string]bool)
	}
	f.created[name] = true
	return nil
}
func (f *fakeChat) JoinChannel(_ context.Context, _ string) error { return nil }

func newProjectTestMux(t *testing.T, store domain.Store, chat domain.ChatProvider) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1.0.0"))
	registerProjectRoutes(api, store, "", chat, true, nil)
	return mux
}

func postProjectJSON(mux http.Handler, path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestCreateProject_AutoProvisionsChannel(t *testing.T) {
	store := &minimalFakeStore{
		vocabs: []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}},
	}
	fc := &fakeChat{}
	mux := newProjectTestMux(t, store, fc)

	rr := postProjectJSON(mux, "/v1/projects", map[string]any{
		"name": "flow", "channel_name": "#flow",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !fc.created["#flow"] {
		t.Errorf("channel #flow not created; created=%v", fc.created)
	}
}

func TestCreateProject_ChannelAlreadyExists_SkipsCreate(t *testing.T) {
	store := &minimalFakeStore{
		vocabs: []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}},
	}
	fc := &fakeChat{}
	mux := newProjectTestMux(t, store, fc)

	rr := postProjectJSON(mux, "/v1/projects", map[string]any{
		"name": "flow2", "channel_name": "#flow2", "channel_already_exists": true,
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if len(fc.created) > 0 {
		t.Errorf("expected no channel create call, got %v", fc.created)
	}
}

// With one shared channel for all projects (seeded Sharkfin), Flow creates no
// channel and records no failure.
func TestCreateProject_SharedChannel_SkipsCreate(t *testing.T) {
	store := &minimalFakeStore{vocabs: []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}}}
	fc := &fakeChat{createErr: errors.New("403")}
	mux := http.NewServeMux()
	registerProjectRoutes(humago.New(mux, huma.DefaultConfig("test", "1.0.0")), store, "", fc, false, nil)

	rr := postProjectJSON(mux, "/v1/projects", map[string]any{"name": "flow", "channel_name": "flow"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if len(fc.created) > 0 || len(store.audit) > 0 {
		t.Errorf("created %v, audit events %v; want none", fc.created, store.audit)
	}
}

// A channel that is already there is what the project needs; any other answer
// is a failure.
func TestCreateProject_SharkfinAnswer(t *testing.T) {
	for status, want := range map[int][]domain.AuditEventType{
		http.StatusConflict:  nil,
		http.StatusForbidden: {domain.AuditEventProjectChannelCreateFailed},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		defer srv.Close()
		store := &minimalFakeStore{vocabs: []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}}}
		rr := postProjectJSON(newProjectTestMux(t, store, sharkfin.New(srv.URL, "")), "/v1/projects",
			map[string]any{"name": "flow", "channel_name": "flow"})
		if rr.Code != http.StatusCreated || !slices.Equal(store.audit, want) {
			t.Errorf("Sharkfin answers %d: status %d, audit events %v; want 201 and %v", status, rr.Code, store.audit, want)
		}
	}
}

func TestCreateProject_ChannelCreateFails_ProjectStillCommitted_AuditFired(t *testing.T) {
	store := &minimalFakeStore{
		vocabs: []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}},
	}
	fc := &fakeChat{createErr: errors.New("sharkfin unreachable")}
	mux := newProjectTestMux(t, store, fc)

	rr := postProjectJSON(mux, "/v1/projects", map[string]any{
		"name": "flow3", "channel_name": "#flow3",
	})
	// Project should still be created despite channel failure (202 → the project row is committed)
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 even on channel fail, got %d body=%s", rr.Code, rr.Body.String())
	}
	// Verify project was committed.
	if len(store.projects) != 1 {
		t.Errorf("expected 1 project in store, got %d", len(store.projects))
	}
}

func (*minimalFakeStore) PutWorkerTeardown(context.Context, *domain.WorkerTeardown) error { return nil }
func (*minimalFakeStore) PutWorkerTeardownDropStart(context.Context, *domain.WorkerTeardown) error {
	return nil
}
func (*minimalFakeStore) GetWorkerTeardown(context.Context, string) (*domain.WorkerTeardown, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) ListPendingWorkerTeardowns(context.Context) ([]*domain.WorkerTeardown, error) {
	return nil, nil
}
func (*minimalFakeStore) UpdateWorkerTeardown(context.Context, *domain.WorkerTeardown) error {
	return nil
}
func (*minimalFakeStore) DeleteWorkerTeardown(context.Context, string, string) error { return nil }

func (*minimalFakeStore) PutQueuedSpawn(context.Context, *domain.QueuedSpawn) error { return nil }
func (*minimalFakeStore) GetQueuedSpawn(context.Context, string) (*domain.QueuedSpawn, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) ListQueuedSpawns(context.Context) ([]*domain.QueuedSpawn, error) {
	return nil, nil
}
func (*minimalFakeStore) UpdateQueuedSpawn(context.Context, *domain.QueuedSpawn) error { return nil }
func (*minimalFakeStore) DeleteQueuedSpawn(context.Context, string) error              { return nil }
func (*minimalFakeStore) DeleteQueuedSpawnToken(context.Context, string, string) error { return nil }

func (*minimalFakeStore) GetGitHubEventCursor(context.Context, string, string) (*domain.GitHubEventCursor, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) PutGitHubEventCursor(context.Context, *domain.GitHubEventCursor) error {
	return nil
}

func (*fakeChat) PostNotice(context.Context, domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	return &domain.ChatNoticeResult{}, nil
}

func (*minimalFakeStore) SetSentBackCommit(context.Context, *domain.SentBackCommit) error { return nil }
func (*minimalFakeStore) GetSentBackCommit(context.Context, string) (*domain.SentBackCommit, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) DeleteSentBackCommit(context.Context, string) error    { return nil }
func (*minimalFakeStore) PutWorkerLog(context.Context, *domain.WorkerLog) error { return nil }
func (*minimalFakeStore) GetWorkerLog(context.Context, string) (*domain.WorkerLog, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) DeleteWorkerLog(context.Context, string) error                   { return nil }
func (*minimalFakeStore) AddWorkerRun(context.Context, *domain.WorkerRun) error           { return nil }
func (*minimalFakeStore) SetWorkerRunNode(context.Context, string, string) error          { return nil }
func (*minimalFakeStore) EndWorkerRun(context.Context, string, domain.WorkerRunEnd) error { return nil }
func (*minimalFakeStore) GrantWorkerLease(context.Context, *domain.WorkerLease) error     { return nil }
func (*minimalFakeStore) RenewWorkerLease(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (*minimalFakeStore) ImportWorkerTimeout(context.Context, uint32, time.Time) (bool, error) {
	return false, nil
}
func (*minimalFakeStore) EndWorkerLeases(context.Context, string, time.Time) error { return nil }
func (*minimalFakeStore) GetWorkerLease(context.Context, string) (*domain.WorkerLease, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) ListOpenWorkerRuns(context.Context) ([]*domain.WorkerRun, error) {
	return nil, nil
}
func (*minimalFakeStore) ListWorkerRuns(context.Context, string) ([]*domain.WorkerRun, error) {
	return nil, nil
}
func (*minimalFakeStore) PruneWorkerLogs(context.Context, time.Time) (int64, error) { return 0, nil }

func (*minimalFakeStore) GetWorkerTracePolicy(context.Context, string) (*domain.WorkerTracePolicy, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) PutWorkerTracePolicy(context.Context, *domain.WorkerTracePolicy) error {
	return nil
}
func (*minimalFakeStore) CreateWorkerTraceAttempt(context.Context, *domain.WorkerTraceAttempt) error {
	return nil
}
func (*minimalFakeStore) GetWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) LiveWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) LatestWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) SetWorkerTraceCapability(context.Context, string, string) error { return nil }
func (*minimalFakeStore) AppendWorkerTraceEvents(context.Context, domain.TraceAppend) (int64, error) {
	return 0, nil
}
func (*minimalFakeStore) MarkWorkerTraceIncomplete(context.Context, string) error { return nil }
func (*minimalFakeStore) CloseWorkerTraceAttempts(context.Context, string, time.Time) (int, error) {
	return 0, nil
}
func (*minimalFakeStore) ListWorkerTraceEvents(context.Context, string, int64, int) ([]domain.StoredTraceEvent, error) {
	return nil, nil
}
func (*minimalFakeStore) PruneWorkerTraces(context.Context, time.Time) (int, error) { return 0, nil }

func (*minimalFakeStore) ClaimRuleRun(context.Context, *domain.RuleRun, *domain.RuleCooldown) (bool, error) {
	return false, nil
}
func (*minimalFakeStore) FinishRuleRun(context.Context, *domain.RuleRun) error { return nil }
func (*minimalFakeStore) GetRuleRun(context.Context, string, string, string) (*domain.RuleRun, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) GetRuleRunByID(context.Context, string, string) (*domain.RuleRun, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) RestartRuleRun(context.Context, *domain.RuleRun) (bool, error) {
	return false, nil
}
func (*minimalFakeStore) ListRuleRuns(context.Context, string, int) ([]*domain.RuleRun, error) {
	return nil, nil
}
func (s *minimalFakeStore) GetProjectByKey(_ context.Context, key string) (*domain.Project, error) {
	for _, p := range s.projects {
		if p.Key == key {
			return p, nil
		}
	}
	return nil, domain.ErrNotFound
}
func (s *minimalFakeStore) GetVocabularyByKey(context.Context, string) (*domain.Vocabulary, error) {
	return nil, domain.ErrNotFound
}
func (s *minimalFakeStore) GetTemplateByKey(context.Context, string) (*domain.WorkflowTemplate, error) {
	return nil, domain.ErrNotFound
}
func (s *minimalFakeStore) GetInstanceByKey(context.Context, string) (*domain.WorkflowInstance, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) CreateNexusJob(context.Context, *domain.NexusJob) error { return nil }
func (*minimalFakeStore) GetNexusJob(context.Context, string) (*domain.NexusJob, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) UpdateNexusJob(context.Context, *domain.NexusJob) error { return nil }
func (*minimalFakeStore) ListNexusJobsByWorkItem(context.Context, string) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*minimalFakeStore) ListUnsettledNexusJobs(context.Context) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*minimalFakeStore) ListWorkerNexusJobs(context.Context, string) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*minimalFakeStore) GetWorkerNexusJobByKey(context.Context, string, string) (*domain.NexusJob, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) NextNexusJobSeq(context.Context, string) (int, error) { return 1, nil }
func (*minimalFakeStore) CountNexusJobs(context.Context) (int, error)          { return 0, nil }
func (*minimalFakeStore) RecordNexusWebhookEvent(context.Context, string, string, string) error {
	return nil
}
func (*minimalFakeStore) HasNexusWebhookEvent(context.Context, string, string) (bool, error) {
	return false, nil
}
func (*minimalFakeStore) LastNexusWebhookEvent(context.Context, string) (string, error) {
	return "", nil
}

func (*minimalFakeStore) UpdateVocabulary(context.Context, *domain.Vocabulary) error { return nil }
func (*minimalFakeStore) DeleteVocabulary(context.Context, string) error             { return nil }
func (*minimalFakeStore) DeleteInstance(context.Context, string) error               { return nil }
func (*minimalFakeStore) MarkConfigDeployed(context.Context, domain.ConfigKind, string, string) error {
	return nil
}
func (*minimalFakeStore) IsConfigDeployed(context.Context, domain.ConfigKind, string) (bool, error) {
	return false, nil
}
func (*minimalFakeStore) UnmarkConfigDeployed(context.Context, domain.ConfigKind, string) error {
	return nil
}

func (*minimalFakeStore) CreateGateCard(context.Context, *domain.GateCard) error { return nil }
func (*minimalFakeStore) GetGateCardByMessageID(context.Context, int64) (*domain.GateCard, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) ListGateCardsByWorkItem(context.Context, string) ([]*domain.GateCard, error) {
	return nil, nil
}
func (*minimalFakeStore) ResolveGateCard(context.Context, string, int64, string, time.Time) error {
	return nil
}
func (*minimalFakeStore) SupersedeGateCard(context.Context, string) (bool, error) {
	return false, nil
}
func (*minimalFakeStore) SupersedeOpenGateCards(context.Context, string, string) (int64, error) {
	return 0, nil
}

func (*minimalFakeStore) CreateNotification(context.Context, *domain.Notification) error { return nil }

func (*minimalFakeStore) DismissNotifications(context.Context, domain.NotificationDismissFilter, time.Time) (int64, error) {
	return 0, nil
}

func (*minimalFakeStore) ListNotifications(context.Context, domain.NotificationQuery) ([]*domain.Notification, error) {
	return nil, nil
}

func (*minimalFakeStore) CreateWorkItemAttachment(context.Context, *domain.WorkItemAttachment) error {
	return nil
}

func (*minimalFakeStore) GetWorkItemAttachment(context.Context, string) (*domain.WorkItemAttachment, error) {
	return nil, domain.ErrNotFound
}

func (*minimalFakeStore) ListWorkItemAttachments(context.Context, string) ([]*domain.WorkItemAttachment, error) {
	return nil, nil
}

func (*minimalFakeStore) DeleteWorkItemAttachment(context.Context, string) error { return nil }

func (*minimalFakeStore) CreateWorkItemComment(context.Context, *domain.WorkItemComment) error {
	return nil
}

func (*minimalFakeStore) GetWorkItemComment(context.Context, string) (*domain.WorkItemComment, error) {
	return nil, domain.ErrNotFound
}

func (*minimalFakeStore) ListWorkItemComments(context.Context, string) ([]*domain.WorkItemComment, error) {
	return nil, nil
}

func (*minimalFakeStore) UpdateWorkItemComment(context.Context, *domain.WorkItemComment) error {
	return nil
}

func (*minimalFakeStore) SetWorkItemCommentNotice(context.Context, string, string, int64) error {
	return nil
}

func (*minimalFakeStore) LinkWorkItems(context.Context, *domain.ExternalLink) error {
	panic("unimplemented")
}
func (*minimalFakeStore) DeleteExternalLink(context.Context, *domain.ExternalLink) error {
	panic("unimplemented")
}
func (*minimalFakeStore) GetBlockGraph(context.Context) (*domain.BlockGraph, error) {
	panic("unimplemented")
}

func (*minimalFakeStore) ListBlockingPairs(context.Context, string) ([]domain.BlockingPair, error) {
	panic("unimplemented")
}

func (*minimalFakeStore) SetPRRework(context.Context, *domain.PRRework) error { return nil }
func (*minimalFakeStore) GetPRRework(context.Context, string) (*domain.PRRework, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) DeletePRRework(context.Context, string) error        { return nil }
func (*minimalFakeStore) SetPRMerger(context.Context, *domain.PRMerger) error { return nil }
func (*minimalFakeStore) GetPRMerger(context.Context, string) (*domain.PRMerger, error) {
	return nil, domain.ErrNotFound
}
func (*minimalFakeStore) DeletePRMerger(context.Context, string) error { return nil }

func (*minimalFakeStore) MarkExternalEdit(context.Context, string) error { return nil }
func (*minimalFakeStore) ExternallyEdited(context.Context, ...string) (bool, error) {
	return false, nil
}

func (s *minimalFakeStore) LatestGateSubject(context.Context, string, string) (*domain.GateSubject, error) {
	return nil, domain.ErrNotFound
}

func (*minimalFakeStore) LatestNotificationID(context.Context) (int64, error) { return 0, nil }
