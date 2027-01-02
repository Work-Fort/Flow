// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// minimalBotStore extends minimalFakeStore with bot operations.
type minimalBotStore struct {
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
	domain.ScheduleStore
	domain.AttachmentUploadStore // unused
	domain.MediaObjectStore      // unused

	minimalFakeStore
	bots []*domain.Bot
}

func (s *minimalBotStore) CreateBot(_ context.Context, b *domain.Bot) error {
	s.bots = append(s.bots, b)
	return nil
}
func (s *minimalBotStore) GetBotByID(_ context.Context, id string) (*domain.Bot, error) {
	for _, b := range s.bots {
		if b.ID == id {
			return b, nil
		}
	}
	return nil, domain.ErrNotFound
}
func (s *minimalBotStore) GetBotByProject(_ context.Context, projectID string) (*domain.Bot, error) {
	for _, b := range s.bots {
		if b.ProjectID == projectID {
			return b, nil
		}
	}
	return nil, domain.ErrNotFound
}
func (s *minimalBotStore) GetBotByKeyHash(_ context.Context, keyHash string) (*domain.Bot, error) {
	for _, b := range s.bots {
		if b.APIKeyHash == keyHash {
			return b, nil
		}
	}
	return nil, domain.ErrNotFound
}
func (s *minimalBotStore) DeleteBotByProject(_ context.Context, projectID string) error {
	for i, b := range s.bots {
		if b.ProjectID == projectID {
			s.bots = append(s.bots[:i], s.bots[i+1:]...)
			return nil
		}
	}
	return domain.ErrNotFound
}
func (s *minimalBotStore) UpdateBot(_ context.Context, b *domain.Bot) error {
	for i, existing := range s.bots {
		if existing.ID == b.ID {
			s.bots[i] = b
			return nil
		}
	}
	return domain.ErrNotFound
}

func newBotTestMux(t *testing.T, store domain.Store) *http.ServeMux {
	t.Helper()
	return newBotTestMuxIn(store, t.TempDir())
}

// newBotTestMuxIn has Flow write key files to keysDir, or none if it is empty.
func newBotTestMuxIn(store domain.Store, keysDir string) *http.ServeMux {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1.0.0"))
	registerProjectRoutes(api, store, keysDir, nil, true, nil)
	registerBotKeyRoutes(api, store, keysDir, nil)
	return mux
}

func postJSON2(mux http.Handler, path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestCreateBot_SelfGeneratesScopedKey_ReturnsPlaintextOnce(t *testing.T) {
	store := &minimalBotStore{
		minimalFakeStore: minimalFakeStore{
			projects: []*domain.Project{{ID: "prj_1", Name: "flow", ChannelName: "#flow", VocabularyID: "voc_1"}},
			vocabs:   []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}},
		},
	}
	mux := newBotTestMux(t, store)

	rr := postJSON2(mux, "/v1/projects/prj_1/bot", map[string]any{
		"hive_role_assignments": []string{"developer"},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create bot status=%d body=%s", rr.Code, rr.Body.String())
	}

	var body struct {
		Bot             map[string]any `json:"bot"`
		PlaintextAPIKey string         `json:"plaintext_api_key"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(body.PlaintextAPIKey, flowauth.KeyPrefix) {
		t.Errorf("plaintext = %q, want %s prefix", body.PlaintextAPIKey, flowauth.KeyPrefix)
	}
	if len(store.bots) == 0 || store.bots[0].APIKeyHash != flowauth.HashKey(body.PlaintextAPIKey) {
		t.Fatal("stored bot hash mismatch")
	}

	// Rotate key replaces hash and returns a new flk_ key.
	rrRot := postJSON2(mux, "/v1/projects/prj_1/bot/rotate-key", nil)
	if rrRot.Code != http.StatusOK {
		t.Fatalf("rotate status=%d body=%s", rrRot.Code, rrRot.Body.String())
	}
	var rotBody struct {
		PlaintextAPIKey string `json:"plaintext_api_key"`
	}
	if err := json.NewDecoder(rrRot.Body).Decode(&rotBody); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rotBody.PlaintextAPIKey, flowauth.KeyPrefix) || rotBody.PlaintextAPIKey == body.PlaintextAPIKey {
		t.Errorf("rotated key invalid or unchanged: %q", rotBody.PlaintextAPIKey)
	}
}

func TestCreateBot_BYOKey_SkipsGeneration(t *testing.T) {
	store := &minimalBotStore{
		minimalFakeStore: minimalFakeStore{
			projects: []*domain.Project{{ID: "prj_2", Name: "hive", ChannelName: "#hive", VocabularyID: "voc_1"}},
			vocabs:   []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}},
		},
	}
	mux := newBotTestMux(t, store)

	rr := postJSON2(mux, "/v1/projects/prj_2/bot", map[string]any{
		"bring_your_own_key": true,
		"api_key":            "flk_manual_test_key",
		"api_key_id":         "flk_manual",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if len(store.bots) == 0 || store.bots[0].APIKeyID != "flk_manual" {
		t.Errorf("expected manual key id, got %v", store.bots)
	}
}

func TestGetBot_NeverReturnsPlaintext(t *testing.T) {
	store := &minimalBotStore{
		minimalFakeStore: minimalFakeStore{
			projects: []*domain.Project{{ID: "prj_3", Name: "test", ChannelName: "#test", VocabularyID: "voc_1"}},
			vocabs:   []*domain.Vocabulary{{ID: "voc_sdlc", Name: "sdlc"}},
		},
		bots: []*domain.Bot{{ID: "bot_1", ProjectID: "prj_3", APIKeyID: "flk_1", HiveRoleAssignments: []string{}}},
	}
	mux := newBotTestMux(t, store)

	req := httptest.NewRequest(http.MethodGet, "/v1/projects/prj_3/bot", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "plaintext_api_key") {
		t.Errorf("GET bot leaked plaintext: %s", rr.Body.String())
	}
}

func (*minimalBotStore) PutWorkerTeardown(context.Context, *domain.WorkerTeardown) error { return nil }
func (*minimalBotStore) PutWorkerTeardownDropStart(context.Context, *domain.WorkerTeardown) error {
	return nil
}
func (*minimalBotStore) GetWorkerTeardown(context.Context, string) (*domain.WorkerTeardown, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) ListPendingWorkerTeardowns(context.Context) ([]*domain.WorkerTeardown, error) {
	return nil, nil
}
func (*minimalBotStore) UpdateWorkerTeardown(context.Context, *domain.WorkerTeardown) error {
	return nil
}
func (*minimalBotStore) DeleteWorkerTeardown(context.Context, string, string) error { return nil }

func (*minimalBotStore) PutQueuedSpawn(context.Context, *domain.QueuedSpawn) error { return nil }
func (*minimalBotStore) GetQueuedSpawn(context.Context, string) (*domain.QueuedSpawn, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) ListQueuedSpawns(context.Context) ([]*domain.QueuedSpawn, error) {
	return nil, nil
}
func (*minimalBotStore) UpdateQueuedSpawn(context.Context, *domain.QueuedSpawn) error { return nil }
func (*minimalBotStore) DeleteQueuedSpawn(context.Context, string) error              { return nil }
func (*minimalBotStore) DeleteQueuedSpawnToken(context.Context, string, string) error { return nil }

func (*minimalBotStore) GetGitHubEventCursor(context.Context, string, string) (*domain.GitHubEventCursor, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) PutGitHubEventCursor(context.Context, *domain.GitHubEventCursor) error {
	return nil
}

func (*minimalBotStore) SetSentBackCommit(context.Context, *domain.SentBackCommit) error { return nil }
func (*minimalBotStore) GetSentBackCommit(context.Context, string) (*domain.SentBackCommit, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) DeleteSentBackCommit(context.Context, string) error    { return nil }
func (*minimalBotStore) PutWorkerLog(context.Context, *domain.WorkerLog) error { return nil }
func (*minimalBotStore) GetWorkerLog(context.Context, string) (*domain.WorkerLog, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) DeleteWorkerLog(context.Context, string) error                   { return nil }
func (*minimalBotStore) AddWorkerRun(context.Context, *domain.WorkerRun) error           { return nil }
func (*minimalBotStore) SetWorkerRunNode(context.Context, string, string) error          { return nil }
func (*minimalBotStore) EndWorkerRun(context.Context, string, domain.WorkerRunEnd) error { return nil }
func (*minimalBotStore) GrantWorkerLease(context.Context, *domain.WorkerLease) error     { return nil }
func (*minimalBotStore) RenewWorkerLease(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (*minimalBotStore) ImportWorkerTimeout(context.Context, uint32, time.Time) (bool, error) {
	return false, nil
}
func (*minimalBotStore) EndWorkerLeases(context.Context, string, time.Time) error { return nil }
func (*minimalBotStore) GetWorkerLease(context.Context, string) (*domain.WorkerLease, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) ListOpenWorkerRuns(context.Context) ([]*domain.WorkerRun, error) {
	return nil, nil
}
func (*minimalBotStore) ListWorkerRuns(context.Context, string) ([]*domain.WorkerRun, error) {
	return nil, nil
}
func (*minimalBotStore) PruneWorkerLogs(context.Context, time.Time) (int64, error) { return 0, nil }

func (*minimalBotStore) GetWorkerTracePolicy(context.Context, string) (*domain.WorkerTracePolicy, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) PutWorkerTracePolicy(context.Context, *domain.WorkerTracePolicy) error {
	return nil
}
func (*minimalBotStore) CreateWorkerTraceAttempt(context.Context, *domain.WorkerTraceAttempt) error {
	return nil
}
func (*minimalBotStore) GetWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) LiveWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) LatestWorkerTraceAttempt(context.Context, string) (*domain.WorkerTraceAttempt, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) SetWorkerTraceCapability(context.Context, string, string) error { return nil }
func (*minimalBotStore) AppendWorkerTraceEvents(context.Context, domain.TraceAppend) (int64, error) {
	return 0, nil
}
func (*minimalBotStore) MarkWorkerTraceIncomplete(context.Context, string) error { return nil }
func (*minimalBotStore) CloseWorkerTraceAttempts(context.Context, string, time.Time) (int, error) {
	return 0, nil
}
func (*minimalBotStore) ListWorkerTraceEvents(context.Context, string, int64, int) ([]domain.StoredTraceEvent, error) {
	return nil, nil
}
func (*minimalBotStore) PruneWorkerTraces(context.Context, time.Time) (int, error) { return 0, nil }

func (*minimalBotStore) ClaimRuleRun(context.Context, *domain.RuleRun, *domain.RuleCooldown) (bool, error) {
	return false, nil
}
func (*minimalBotStore) FinishRuleRun(context.Context, *domain.RuleRun) error { return nil }
func (*minimalBotStore) GetRuleRun(context.Context, string, string, string) (*domain.RuleRun, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) GetRuleRunByID(context.Context, string, string) (*domain.RuleRun, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) RestartRuleRun(context.Context, *domain.RuleRun) (bool, error) {
	return false, nil
}
func (*minimalBotStore) ListRuleRuns(context.Context, string, int) ([]*domain.RuleRun, error) {
	return nil, nil
}
func (*minimalBotStore) CreateNexusJob(context.Context, *domain.NexusJob) error { return nil }
func (*minimalBotStore) GetNexusJob(context.Context, string) (*domain.NexusJob, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) UpdateNexusJob(context.Context, *domain.NexusJob) error { return nil }
func (*minimalBotStore) ListNexusJobsByWorkItem(context.Context, string) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*minimalBotStore) ListUnsettledNexusJobs(context.Context) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*minimalBotStore) ListWorkerNexusJobs(context.Context, string) ([]*domain.NexusJob, error) {
	return nil, nil
}
func (*minimalBotStore) GetWorkerNexusJobByKey(context.Context, string, string) (*domain.NexusJob, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) NextNexusJobSeq(context.Context, string) (int, error) { return 1, nil }
func (*minimalBotStore) CountNexusJobs(context.Context) (int, error)          { return 0, nil }
func (*minimalBotStore) RecordNexusWebhookEvent(context.Context, string, string, string) error {
	return nil
}
func (*minimalBotStore) HasNexusWebhookEvent(context.Context, string, string) (bool, error) {
	return false, nil
}
func (*minimalBotStore) LastNexusWebhookEvent(context.Context, string) (string, error) {
	return "", nil
}

func (*minimalBotStore) CreateGateCard(context.Context, *domain.GateCard) error { return nil }
func (*minimalBotStore) GetGateCardByMessageID(context.Context, int64) (*domain.GateCard, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) ListGateCardsByWorkItem(context.Context, string) ([]*domain.GateCard, error) {
	return nil, nil
}
func (*minimalBotStore) ResolveGateCard(context.Context, string, int64, string, time.Time) error {
	return nil
}
func (*minimalBotStore) SupersedeGateCard(context.Context, string) (bool, error) {
	return false, nil
}
func (*minimalBotStore) SupersedeOpenGateCards(context.Context, string, string) (int64, error) {
	return 0, nil
}

func (*minimalBotStore) CreateNotification(context.Context, *domain.Notification) error { return nil }

func (*minimalBotStore) DismissNotifications(context.Context, domain.NotificationDismissFilter, time.Time) (int64, error) {
	return 0, nil
}

func (*minimalBotStore) ListNotifications(context.Context, domain.NotificationQuery) ([]*domain.Notification, error) {
	return nil, nil
}

func (*minimalBotStore) CreateWorkItemAttachment(context.Context, *domain.WorkItemAttachment) error {
	return nil
}

func (*minimalBotStore) GetWorkItemAttachment(context.Context, string) (*domain.WorkItemAttachment, error) {
	return nil, domain.ErrNotFound
}

func (*minimalBotStore) ListWorkItemAttachments(context.Context, string) ([]*domain.WorkItemAttachment, error) {
	return nil, nil
}

func (*minimalBotStore) DeleteWorkItemAttachment(context.Context, string) error { return nil }

func (*minimalBotStore) CreateWorkItemComment(context.Context, *domain.WorkItemComment) error {
	return nil
}

func (*minimalBotStore) GetWorkItemComment(context.Context, string) (*domain.WorkItemComment, error) {
	return nil, domain.ErrNotFound
}

func (*minimalBotStore) ListWorkItemComments(context.Context, string) ([]*domain.WorkItemComment, error) {
	return nil, nil
}

func (*minimalBotStore) UpdateWorkItemComment(context.Context, *domain.WorkItemComment) error {
	return nil
}

func (*minimalBotStore) SetWorkItemCommentNotice(context.Context, string, string, int64) error {
	return nil
}

func (*minimalBotStore) LinkWorkItems(context.Context, *domain.ExternalLink) error {
	panic("unimplemented")
}
func (*minimalBotStore) DeleteExternalLink(context.Context, *domain.ExternalLink) error {
	panic("unimplemented")
}
func (*minimalBotStore) GetBlockGraph(context.Context) (*domain.BlockGraph, error) {
	panic("unimplemented")
}

func (*minimalBotStore) ListBlockingPairs(context.Context, string) ([]domain.BlockingPair, error) {
	panic("unimplemented")
}

func (*minimalBotStore) SetPRRework(context.Context, *domain.PRRework) error { return nil }
func (*minimalBotStore) GetPRRework(context.Context, string) (*domain.PRRework, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) DeletePRRework(context.Context, string) error        { return nil }
func (*minimalBotStore) SetPRMerger(context.Context, *domain.PRMerger) error { return nil }
func (*minimalBotStore) GetPRMerger(context.Context, string) (*domain.PRMerger, error) {
	return nil, domain.ErrNotFound
}
func (*minimalBotStore) DeletePRMerger(context.Context, string) error { return nil }

func (*minimalBotStore) MarkExternalEdit(context.Context, string) error { return nil }
func (*minimalBotStore) ExternallyEdited(context.Context, ...string) (bool, error) {
	return false, nil
}

func (s *minimalBotStore) LatestGateSubject(context.Context, string, string) (*domain.GateSubject, error) {
	return nil, domain.ErrNotFound
}

func (*minimalBotStore) LatestNotificationID(context.Context) (int64, error) { return 0, nil }

// Keys are also written to files if there is a directory for them, and only then.
func TestBotKeyFiles(t *testing.T) {
	for _, withDir := range []bool{true, false} {
		t.Run(fmt.Sprintf("directory %v", withDir), func(t *testing.T) {
			t.Chdir(t.TempDir()) // where a path without a directory would end up
			dir := ""
			if withDir {
				dir = filepath.Join(t.TempDir(), "keys")
			}
			store := &minimalBotStore{minimalFakeStore: minimalFakeStore{
				projects: []*domain.Project{{ID: "prj_1", Name: "flow", ChannelName: "#flow", VocabularyID: "voc_1"}},
			}}
			mux := newBotTestMuxIn(store, dir)
			for _, c := range []struct {
				path   string
				status int
			}{{"/v1/projects/prj_1/bot", http.StatusCreated}, {"/v1/projects/prj_1/bot/rotate-key", http.StatusOK}} {
				rr := postJSON2(mux, c.path, map[string]any{})
				var body struct {
					Key string `json:"plaintext_api_key"`
				}
				if err := json.NewDecoder(rr.Body).Decode(&body); err != nil || rr.Code != c.status || body.Key == "" {
					t.Fatalf("POST %s = %d, %v", c.path, rr.Code, err)
				}
				if store.bots[0].APIKeyHash != flowauth.HashKey(body.Key) {
					t.Errorf("POST %s: the stored hash isn't that of the key", c.path)
				}
				if withDir {
					if got, err := os.ReadFile(filepath.Join(dir, store.bots[0].ID)); err != nil || string(got) != body.Key {
						t.Errorf("POST %s: key file = %q, %v", c.path, got, err)
					}
				}
			}
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "/v1/projects/prj_1/bot", nil))
			if rr.Code != http.StatusNoContent || len(store.bots) != 0 {
				t.Errorf("delete = %d, left %v", rr.Code, store.bots)
			}
			for _, d := range []string{".", dir} {
				if d == "" {
					continue
				}
				if left, err := os.ReadDir(d); err != nil || len(left) != 0 {
					t.Errorf("files in %s: %v, %v", d, left, err)
				}
			}
		})
	}
}
