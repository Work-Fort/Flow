// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

type TemplateStore interface {
	CreateTemplate(ctx context.Context, t *WorkflowTemplate) error
	GetTemplate(ctx context.Context, id string) (*WorkflowTemplate, error)
	// GetTemplateByKey returns the template whose key is key, or ErrNotFound.
	GetTemplateByKey(ctx context.Context, key string) (*WorkflowTemplate, error)
	ListTemplates(ctx context.Context) ([]*WorkflowTemplate, error)
	UpdateTemplate(ctx context.Context, t *WorkflowTemplate) error
	DeleteTemplate(ctx context.Context, id string) error
	// GetStep and GetTransition look up a single row by ID, returning
	// ErrNotFound when it does not exist.
	GetStep(ctx context.Context, id string) (*Step, error)
	GetTransition(ctx context.Context, id string) (*Transition, error)
}

type InstanceStore interface {
	CreateInstance(ctx context.Context, i *WorkflowInstance) error
	GetInstance(ctx context.Context, id string) (*WorkflowInstance, error)
	// GetInstanceByKey returns the instance whose key is key, or ErrNotFound.
	GetInstanceByKey(ctx context.Context, key string) (*WorkflowInstance, error)
	ListInstances(ctx context.Context, teamID string) ([]*WorkflowInstance, error)
	ListInstancesByProject(ctx context.Context, projectID string) ([]*WorkflowInstance, error)
	// UpdateInstance changes an instance's team and project only through
	// i.Move. It checks and moves in one transaction: *MoveBlockedError while
	// open items are in milestones that the moved instance's items may not be
	// in, ErrStaleWrite when the instance is no longer where Move says.
	UpdateInstance(ctx context.Context, i *WorkflowInstance) error
}

type WorkItemStore interface {
	// CreateWorkItem and UpdateWorkItem ignore w.ApprovedCommit, so that a
	// writer holding a stale item cannot revert an approval. UpdateWorkItem
	// ignores w.Tags for the same reason: PatchWorkItem changes them.
	CreateWorkItem(ctx context.Context, w *WorkItem) error
	GetWorkItem(ctx context.Context, id string) (*WorkItem, error)
	// ListWorkItems filters by instanceID (required), stepID, agentID, priority (all optional except instanceID).
	ListWorkItems(ctx context.Context, instanceID, stepID, agentID string, priority Priority) ([]*WorkItem, error)
	// ListWorkItemsByAgent returns all work items assigned to the given agent across all instances.
	ListWorkItemsByAgent(ctx context.Context, agentID string) ([]*WorkItem, error)
	// ListWorkItemsByProject returns all work items for instances bound to the given project.
	ListWorkItemsByProject(ctx context.Context, projectID string) ([]*WorkItem, error)
	UpdateWorkItem(ctx context.Context, w *WorkItem) error
	// PatchWorkItem applies p to the stored work item atomically
	// (read, check ExpectedUpdatedAt, apply, write in one transaction)
	// and returns the updated item. Returns ErrStaleWrite when
	// p.ExpectedUpdatedAt is set and does not match the stored row.
	PatchWorkItem(ctx context.Context, id string, p *WorkItemPatch) (*WorkItem, error)
	// SearchWorkItems returns at most filter.Limit items of filter.InstanceIDs
	// (after skipping filter.Offset) that match the filter, best match first
	// (see WorkItemSearchFilter). It returns an empty slice when InstanceIDs
	// is empty or Limit is not positive and Unlimited is not set.
	SearchWorkItems(ctx context.Context, filter WorkItemSearchFilter) ([]*WorkItem, error)
	// CountWorkItems returns how many items SearchWorkItems would match
	// with no Limit or Offset.
	CountWorkItems(ctx context.Context, filter WorkItemSearchFilter) (int, error)
	// CountWorkItemsByStep returns the number of items of each instance in
	// instanceIDs at each step, in one query, ordered by instance and step.
	// Steps without items are left out.
	CountWorkItemsByStep(ctx context.Context, instanceIDs []string) ([]WorkItemStepCount, error)
	// CountTags returns how many items of an instance, at any step, have each
	// tag, the most used tag first.
	CountTags(ctx context.Context, instanceID string) ([]TagCount, error)
	// ListBlockingPairs returns each item of an instance that has blockers
	// with each item blocking it, of any instance and at any step, oldest
	// items first. A pair linked in both directions is returned once.
	ListBlockingPairs(ctx context.Context, instanceID string) ([]BlockingPair, error)

	RecordTransition(ctx context.Context, h *TransitionHistory) error
	GetTransitionHistory(ctx context.Context, workItemID string) ([]*TransitionHistory, error)

	UpsertExternalLink(ctx context.Context, link *ExternalLink) error
	// LinkWorkItems saves a link between two items (adapter
	// RuleLinkAdapter, the other item as external ID) in both directions
	// or not at all. It returns ErrNotFound if an item is missing and
	// ErrValidation for a self link, or for a blocks or blocked_by link
	// that would close a cycle.
	LinkWorkItems(ctx context.Context, link *ExternalLink) error
	// DeleteExternalLink removes the link with the item, adapter, type and
	// external ID of link; a link between items in both directions, however
	// many are stored. It returns ErrNotFound if there is none.
	DeleteExternalLink(ctx context.Context, link *ExternalLink) error
	// GetBlockGraph returns the blocks/blocked_by links between existing
	// items, including those stored in one direction only.
	GetBlockGraph(ctx context.Context) (*BlockGraph, error)
	ListExternalLinks(ctx context.Context, workItemID string) ([]ExternalLink, error)
	FindWorkItemByExternalLink(ctx context.Context, adapter, serviceType, externalID string) (*WorkItem, error)
	ListExternalLinksByAdapter(ctx context.Context, adapter, serviceType string) ([]ExternalLink, error)
}

// SentBackCommitStore keeps at most one commit per work item. Never write it
// from a client's item update: that would let a worker skip the check.
type SentBackCommitStore interface {
	// SetSentBackCommit replaces the commit recorded for c.WorkItemID.
	SetSentBackCommit(ctx context.Context, c *SentBackCommit) error
	// GetSentBackCommit returns ErrNotFound when none is recorded.
	GetSentBackCommit(ctx context.Context, workItemID string) (*SentBackCommit, error)
	// DeleteSentBackCommit does nothing when none is recorded.
	DeleteSentBackCommit(ctx context.Context, workItemID string) error
}

// PRReworkStore keeps at most one record per work item sent back with its pull
// request open. Never write it from a client's item update.
type PRReworkStore interface {
	SetPRRework(ctx context.Context, r *PRRework) error
	// GetPRRework returns ErrNotFound when the item has no open rework.
	GetPRRework(ctx context.Context, workItemID string) (*PRRework, error)
	// DeletePRRework does nothing when none is recorded.
	DeletePRRework(ctx context.Context, workItemID string) error
}

// PRMergerStore keeps at most one record per work item. Never write it from a
// client's item update.
type PRMergerStore interface {
	SetPRMerger(ctx context.Context, m *PRMerger) error
	// GetPRMerger returns ErrNotFound when none is recorded.
	GetPRMerger(ctx context.Context, workItemID string) (*PRMerger, error)
	// DeletePRMerger does nothing when none is recorded.
	DeletePRMerger(ctx context.Context, workItemID string) error
}

type ApprovalStore interface {
	RecordApproval(ctx context.Context, a *Approval) error
	ListApprovals(ctx context.Context, workItemID, stepID string) ([]*Approval, error)
}

type ProjectStore interface {
	CreateProject(ctx context.Context, p *Project) error
	GetProject(ctx context.Context, id string) (*Project, error)
	GetProjectByName(ctx context.Context, name string) (*Project, error)
	// GetProjectByKey returns the project whose key is key, or ErrNotFound.
	GetProjectByKey(ctx context.Context, key string) (*Project, error)
	ListProjects(ctx context.Context) ([]*Project, error)
	UpdateProject(ctx context.Context, p *Project) error
	DeleteProject(ctx context.Context, id string) error
}

type BotStore interface {
	CreateBot(ctx context.Context, b *Bot) error
	GetBotByID(ctx context.Context, id string) (*Bot, error)
	GetBotByProject(ctx context.Context, projectID string) (*Bot, error)
	GetBotByKeyHash(ctx context.Context, keyHash string) (*Bot, error)
	DeleteBotByProject(ctx context.Context, projectID string) error
	UpdateBot(ctx context.Context, b *Bot) error
}

type APIKeyStore interface {
	CreateAPIKey(ctx context.Context, k *APIKey) error
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*APIKey, error)
	ListAPIKeys(ctx context.Context) ([]*APIKey, error)
	RevokeAPIKey(ctx context.Context, id string, revokedAt time.Time) error
}

type VocabularyStore interface {
	CreateVocabulary(ctx context.Context, v *Vocabulary) error
	GetVocabulary(ctx context.Context, id string) (*Vocabulary, error)
	GetVocabularyByName(ctx context.Context, name string) (*Vocabulary, error)
	// GetVocabularyByKey returns the vocabulary whose key is key, or ErrNotFound.
	GetVocabularyByKey(ctx context.Context, key string) (*Vocabulary, error)
	ListVocabularies(ctx context.Context) ([]*Vocabulary, error)
}

// Store combines all storage interfaces.
// PolicyStore persists immutable policy revisions.
type PolicyStore interface {
	// GetLatestPolicyRevision returns ErrNotFound when none exists.
	GetLatestPolicyRevision(ctx context.Context) (*PolicyRevision, error)
	GetPolicyRevision(ctx context.Context, revision int64) (*PolicyRevision, error)
	// ListPolicyRevisions returns revisions newest first; limit 0 = no limit.
	ListPolicyRevisions(ctx context.Context, limit, offset int) ([]*PolicyRevision, error)
	// ListPolicyRevisionsBefore returns at most limit revisions older than
	// before, newest first.
	ListPolicyRevisionsBefore(ctx context.Context, before int64, limit int) ([]*PolicyRevision, error)
	// AppendPolicyRevision stores rev as expectedRevision+1. It returns
	// ErrInvalidState when the latest revision is not expectedRevision
	// (0 = no revision yet).
	AppendPolicyRevision(ctx context.Context, expectedRevision int64, rev *PolicyRevision) (*PolicyRevision, error)
	// CreateFirstPolicyRevision stores rev as revision 1 together with its
	// audit event, or nothing. It returns ErrInvalidState when a revision
	// already exists.
	CreateFirstPolicyRevision(ctx context.Context, rev *PolicyRevision, event *AuditEvent) error
}

// LocalSeedStore persists what a local-mode seed delivers.
type LocalSeedStore interface {
	// ImportLocalSeed writes all of seed or nothing. It returns
	// ErrInvalidState when a policy revision already exists.
	ImportLocalSeed(ctx context.Context, seed *LocalSeed) error
	// GetLocalSettings returns ErrNotFound when no seed was imported. The
	// result holds plaintext peer keys and must not leave the daemon.
	GetLocalSettings(ctx context.Context) (*LocalSettings, error)
}

// AgentProviderStore persists agent providers. Its results hold plaintext
// secrets and must not leave the daemon except to a worker. At most one provider
// is the default, and there is one whenever there are providers.
type AgentProviderStore interface {
	// CreateAgentProvider stores p, as the default if it is the first one, and
	// sets p.IsDefault and its times. It returns ErrAlreadyExists for a name
	// that is in use.
	CreateAgentProvider(ctx context.Context, p *AgentProvider) error
	GetAgentProvider(ctx context.Context, id string) (*AgentProvider, error)
	// ListAgentProviders returns every provider, sorted by name.
	ListAgentProviders(ctx context.Context) ([]*AgentProvider, error)
	// UpdateAgentProvider applies patch atomically and returns the result.
	UpdateAgentProvider(ctx context.Context, id string, patch *AgentProviderPatch) (*AgentProvider, error)
	// SetAgentProviderStatus records what is known about the settings of this
	// generation, and reports whether that is news. It does nothing if the
	// provider is gone or has a newer generation.
	SetAgentProviderStatus(ctx context.Context, id string, generation int64, status AgentProviderStatus) (bool, error)
	// MarkAgentProviderSignedIn atomically starts a new generation of a
	// sign-in provider, which is ready, and returns the result. It returns
	// ErrValidation for an API-key provider.
	MarkAgentProviderSignedIn(ctx context.Context, id string) (*AgentProvider, error)
	// DeleteAgentProvider returns ErrHasDependencies for the default while
	// there are others.
	DeleteAgentProvider(ctx context.Context, id string) error
	SetDefaultAgentProvider(ctx context.Context, id string) error
}

// AgentNetworkStore persists the network settings of local mode. The results
// hold plaintext proxy passwords and must not leave the daemon except to a
// worker.
type AgentNetworkStore interface {
	// GetAgentNetwork returns the zero value when nothing was ever stored.
	GetAgentNetwork(ctx context.Context) (AgentNetwork, error)
	// PutAgentNetwork replaces all settings and returns the previous ones.
	PutAgentNetwork(ctx context.Context, n AgentNetwork) (previous AgentNetwork, err error)
}

// WorkerResourceStore persists who owns which Nexus shares and drives.
type WorkerResourceStore interface {
	// ListWorkerResources returns all records, ordered by kind and name.
	ListWorkerResources(ctx context.Context) ([]*WorkerResource, error)
	// PutWorkerResource replaces the owners of a resource and returns the
	// previous ones. Without owners the record is removed.
	PutWorkerResource(ctx context.Context, r *WorkerResource) (previous []WorkerResourceOwner, err error)
	// WorkerResourcesImported reports whether ImportWorkerResources has run.
	WorkerResourcesImported(ctx context.Context) (bool, error)
	// ImportWorkerResources stores the first records, also those without owners.
	// It works once per database; later calls store nothing and return false.
	// Existing records stay as they are.
	ImportWorkerResources(ctx context.Context, list []*WorkerResource) (bool, error)
}

// ExternalEditStore remembers which work items outside callers, or rules using
// their text, created or edited. A mark is never removed.
type ExternalEditStore interface {
	// MarkExternalEdit marks an item, which need not exist yet.
	MarkExternalEdit(ctx context.Context, workItemID string) error
	// ExternallyEdited reports whether any of the items is marked.
	ExternallyEdited(ctx context.Context, workItemIDs ...string) (bool, error)
}

type Store interface {
	TemplateStore
	TemplateImportStore
	ShareDraftStore
	TemplateAdvisoryStore
	InstanceStore
	WorkItemStore
	SentBackCommitStore
	PRReworkStore
	PRMergerStore
	ExternalEditStore
	NexusStore
	ApprovalStore
	GateSubjectStore
	AuditEventStore
	ProjectStore
	BotStore
	APIKeyStore
	VocabularyStore
	WorkerTeardownStore
	WorkerLogStore
	WorkerRunStore
	WorkerLeaseStore
	WorkerTraceStore
	WorkerSpawnQueueStore
	PendingWakeStore
	UserPreferenceStore
	GitHubEventCursorStore
	RuleRunStore
	GateCardStore
	NotificationStore
	PushStore
	WorkItemMediaStore
	AttachmentUploadStore
	MediaObjectStore
	PolicyStore
	LocalSeedStore
	AgentProviderStore
	AgentNetworkStore
	WorkerResourceStore
	RuntimeSettingsStore
	NexusOriginsStore
	ScheduleStore
	MilestoneStore
	ConfigObjectStore
	ConfigDeploymentStore
	HoldStore
	FleetPauseStore
	ProvisioningStore
	ProvisionedStore
	SetupGrantStore
	PublicationStore
	CeremonyStore
	PeerIntakeStore
	UsageStore
	StorageUsageStore
	Ping(ctx context.Context) error
	io.Closer
}

// WorkerTeardownStore persists outstanding worker teardowns.
type WorkerTeardownStore interface {
	// PutWorkerTeardown inserts or replaces the record for a work item.
	PutWorkerTeardown(ctx context.Context, t *WorkerTeardown) error
	// PutWorkerTeardownDropStart is PutWorkerTeardown that also deletes the
	// item's queued start, if any, in one transaction. So a start that is still
	// stored next to such a teardown was requested after it.
	PutWorkerTeardownDropStart(ctx context.Context, t *WorkerTeardown) error
	// GetWorkerTeardown returns ErrNotFound when nothing is outstanding.
	GetWorkerTeardown(ctx context.Context, workItemID string) (*WorkerTeardown, error)
	// ListPendingWorkerTeardowns returns the records that are not wedged.
	ListPendingWorkerTeardowns(ctx context.Context) ([]*WorkerTeardown, error)
	// UpdateWorkerTeardown and DeleteWorkerTeardown do nothing unless the
	// stored token matches.
	UpdateWorkerTeardown(ctx context.Context, t *WorkerTeardown) error
	DeleteWorkerTeardown(ctx context.Context, workItemID, token string) error
}

// WorkerLogStore keeps at most one log per work item, and deletes it with the
// item.
type WorkerLogStore interface {
	// PutWorkerLog inserts or replaces the log of l.WorkItemID.
	PutWorkerLog(ctx context.Context, l *WorkerLog) error
	// GetWorkerLog returns ErrNotFound when none is saved.
	GetWorkerLog(ctx context.Context, workItemID string) (*WorkerLog, error)
	// DeleteWorkerLog does nothing when none is saved.
	DeleteWorkerLog(ctx context.Context, workItemID string) error
	// PruneWorkerLogs deletes the logs of items that reached a step without
	// outgoing transitions before closedBefore. It returns how many.
	PruneWorkerLogs(ctx context.Context, closedBefore time.Time) (int64, error)
}

// WorkerSpawnQueueStore persists worker starts that wait for a free VM slot or
// an agent provider, and starts in progress.
type WorkerSpawnQueueStore interface {
	// PutQueuedSpawn inserts or replaces the record for a work item.
	PutQueuedSpawn(ctx context.Context, q *QueuedSpawn) error
	// GetQueuedSpawn returns ErrNotFound when the item is not queued.
	GetQueuedSpawn(ctx context.Context, workItemID string) (*QueuedSpawn, error)
	// ListQueuedSpawns returns every record, oldest first.
	ListQueuedSpawns(ctx context.Context) ([]*QueuedSpawn, error)
	// UpdateQueuedSpawn does nothing unless the stored token matches, so a
	// record deleted or replaced during an attempt is not brought back.
	UpdateQueuedSpawn(ctx context.Context, q *QueuedSpawn) error
	// DeleteQueuedSpawn removes a work item's record, if any.
	DeleteQueuedSpawn(ctx context.Context, workItemID string) error
	// DeleteQueuedSpawnToken removes a work item's record if its token
	// matches, so a start never removes the record of a newer one.
	DeleteQueuedSpawnToken(ctx context.Context, workItemID, token string) error
}

// PendingWakeStore persists the wakes of agents that are tried again, at most
// one per agent.
type PendingWakeStore interface {
	// PutPendingWake inserts or replaces the wake of w.AgentID.
	PutPendingWake(ctx context.Context, w *PendingWake) error
	// GetPendingWake returns ErrNotFound when the agent has none.
	GetPendingWake(ctx context.Context, agentID string) (*PendingWake, error)
	// ListPendingWakes returns every pending wake, oldest first.
	ListPendingWakes(ctx context.Context) ([]*PendingWake, error)
	// DeletePendingWake removes an agent's wake, if any.
	DeletePendingWake(ctx context.Context, agentID string) error
}

// UserPreferenceStore persists the preferences of each user, under their
// PreferencePrincipal.
type UserPreferenceStore interface {
	// GetUserPreferences returns empty preferences when the user set none.
	GetUserPreferences(ctx context.Context, principal string) (*UserPreferences, error)
	// SetBadgeDueWithin stores the user's badge window; nil removes it.
	SetBadgeDueWithin(ctx context.Context, principal string, d *time.Duration) error
	// SetNoticeMentions stores the choices set in m and keeps the others.
	SetNoticeMentions(ctx context.Context, principal string, m NoticeMentions) error
	// ClearNoticeMentions removes every choice of the user.
	ClearNoticeMentions(ctx context.Context, principal string) error
	// SetQuickViewDiscussionHidden stores whether the quick view hides the discussion.
	SetQuickViewDiscussionHidden(ctx context.Context, principal string, hidden bool) error
	// SetWorkspacePreferences merges views and scopes into the stored ones by
	// instance ID; an empty value removes the entry. It returns ErrValidation,
	// and stores nothing, when either would exceed MaxWorkspacePreferences.
	SetWorkspacePreferences(ctx context.Context, principal string, views, scopes map[string]string) error
}

// ChatProvider posts messages and manages channels in an external chat service.
// It is an optional dependency — if nil, chat notifications are skipped.
type ChatProvider interface {
	// PostMessage sends a message to the named channel and returns the message ID.
	// metadata may be nil.
	PostMessage(ctx context.Context, channel, content string, metadata json.RawMessage) (int64, error)

	// PostNotice sends a message that pings exactly n.Mentions, whatever its
	// text contains, at most once per idempotency key. A message the service
	// will never accept returns ErrValidation, ErrNotFound or ErrInvalidState;
	// any other error may be retried with the same key.
	PostNotice(ctx context.Context, n ChatNotice) (*ChatNoticeResult, error)

	// CreateChannel creates a channel with the given name and visibility. It
	// returns ErrAlreadyExists when there is one with that name.
	CreateChannel(ctx context.Context, name string, public bool) error

	// JoinChannel joins the named channel.
	JoinChannel(ctx context.Context, channel string) error
}

// ChatNotice is a message whose text may be untrusted.
type ChatNotice struct {
	Channel string
	Content string
	// Mentions lists the handles to ping; empty pings nobody.
	Mentions []string
	// IdempotencyKey, when set, makes repeats of the same notice harmless.
	IdempotencyKey string
	// AttachmentIDs are pending uploads (see ChatAttachments) to send with
	// the notice.
	AttachmentIDs []string
}

// ChatNoticeResult describes a delivered notice.
type ChatNoticeResult struct {
	MessageID int64
	// UnresolvedMentions are the handles the chat service does not know, so
	// nobody was pinged for them.
	UnresolvedMentions []string
}

// AuditFilter is the combined filter for ListAuditEventsFiltered.
// Empty/zero-valued fields are ignored. Limit 0 = no limit (handler
// caps at 500). Offset supports pagination.
type AuditFilter struct {
	Project    string
	WorkflowID string
	AgentID    string
	EventType  string    // matches AuditEvent.Type; empty = all types
	Since      time.Time // zero = no lower bound
	Until      time.Time // zero = no upper bound
	Limit      int       // 0 = no limit (handler caps at 500)
	Offset     int       // pagination offset, 0 = start
}

// AuditEventStore persists AuditEvent records. Every scheduler claim,
// release, and renewal writes one event.
type AuditEventStore interface {
	// RecordAuditEvent writes a new event. The store assigns ID and
	// OccurredAt if either is zero-valued.
	RecordAuditEvent(ctx context.Context, e *AuditEvent) error

	// ListAuditEventsByWorkflow returns every event for a workflow ID,
	// oldest first.
	ListAuditEventsByWorkflow(ctx context.Context, workflowID string) ([]*AuditEvent, error)

	// ListAuditEventsByAgent returns every event for an agent, oldest
	// first.
	ListAuditEventsByAgent(ctx context.Context, agentID string) ([]*AuditEvent, error)

	// ListAuditEventsByProject returns every event for a project (matched
	// by the project's name field on AgentClaim), oldest first.
	ListAuditEventsByProject(ctx context.Context, project string) ([]*AuditEvent, error)

	// ListAuditEventsFiltered returns events matching all non-zero fields
	// of f, oldest first. Supports pagination via Limit + Offset.
	ListAuditEventsFiltered(ctx context.Context, f AuditFilter) ([]*AuditEvent, error)

	// PruneAuditEvents deletes audit events for the given project recorded
	// strictly before cutoff, returning the number of deleted rows.
	PruneAuditEvents(ctx context.Context, project string, before time.Time) (int64, error)

	// CountRunningWorkers returns, by instance ID, how many work items have a
	// worker that was started and has not ended since: those whose latest
	// event of WorkerLifecycleEvents is worker_spawned. Instances without one
	// are left out.
	CountRunningWorkers(ctx context.Context) (map[string]int, error)

	// ClaimedProjects returns, by agent ID, the name of the project of the
	// agent's current claim: "" once it is released. Agents that were never
	// claimed are left out.
	ClaimedProjects(ctx context.Context) (map[string]string, error)
}

// RuntimeDriver abstracts the runtime that actually executes an agent's
// adjutant loop. Today there is one concrete driver (Nexus VMs, future
// plan); tomorrow the long-term primary will be k8s pods + CSI
// VolumeSnapshot. Per AGENT-POOL-REMAINING-WORK.md "Load-bearing
// decisions": every method must map 1:1 to k8s primitives (Pods, PVCs,
// CSI snapshots) so the k8s driver is a translation layer, not a
// re-architecture.
//
// Seven methods. Resist bloating it.
type RuntimeDriver interface {
	// StartAgentRuntime brings an agent's runtime online, attaching the
	// per-agent credentials volume and the per-work-item working volume.
	// Returns a handle the caller must pass back to StopAgentRuntime.
	//
	// k8s mapping: create a Pod from a per-role PodTemplate with two
	// volume mounts whose PVCs are creds.ID and work.ID; return
	// {Kind:"k8s-pod", ID: pod.Name}. Nexus mapping: pick a free VM from
	// the pool, attach drives creds.ID + work.ID, start the VM.
	StartAgentRuntime(ctx context.Context, agentID string, creds, work VolumeRef) (RuntimeHandle, error)

	// StopAgentRuntime shuts down a runtime previously started with
	// StartAgentRuntime and detaches its volumes. Idempotent on already-
	// stopped handles.
	//
	// k8s mapping: kubectl delete pod h.ID (with grace period). Nexus
	// mapping: stop VM h.ID, detach drives, return VM to pool.
	StopAgentRuntime(ctx context.Context, h RuntimeHandle) error

	// IsRuntimeAlive returns true when the runtime at h is still
	// executing. Used by higher-level liveness checks; MUST NOT block
	// indefinitely — drivers should cap internal timeouts at ctx's
	// deadline or ~2 s, whichever is smaller.
	//
	// k8s mapping: Pod.Status.Phase == "Running". Nexus mapping: VM
	// status query.
	IsRuntimeAlive(ctx context.Context, h RuntimeHandle) (bool, error)

	// CloneWorkItemVolume forks the project master into a new volume
	// dedicated to `workItemID`. Returns a VolumeRef the caller passes
	// to StartAgentRuntime.
	//
	// k8s mapping: create a VolumeSnapshot of projectMaster.ID, then a
	// PVC dataSourceRef'd at the snapshot (CSI clone-from-snapshot).
	// Nexus mapping: btrfs subvolume snapshot of the master drive into
	// a new drive named work-item-<workItemID>.
	CloneWorkItemVolume(ctx context.Context, projectMaster VolumeRef, workItemID string) (VolumeRef, error)

	// DeleteVolume destroys a volume previously returned from
	// CloneWorkItemVolume. Idempotent.
	//
	// k8s mapping: delete the PVC (CSI driver handles the snapshot/
	// volume reclaim). Nexus mapping: delete the drive.
	DeleteVolume(ctx context.Context, v VolumeRef) error

	// RefreshProjectMaster pulls the given git ref into the project
	// master volume for `projectID`, running whatever warming steps
	// (build, install) the project configures. Creates the volume on
	// first call.
	//
	// k8s mapping: launch a one-shot Job that mounts the master PVC,
	// runs `git pull` + warming script, then exits; CSI snapshot of
	// the resulting PVC becomes the next clone source. Nexus mapping:
	// run an ephemeral VM with the master drive attached, run the
	// warming script, snapshot the result.
	RefreshProjectMaster(ctx context.Context, projectID string, gitRef string) error

	// GetProjectMasterRef returns the VolumeRef for `projectID`'s
	// current master, or a zero-value VolumeRef when the project has no
	// master yet (caller should RefreshProjectMaster first).
	//
	// k8s mapping: return the per-project master PVC name. Nexus
	// mapping: return the project's master drive UUID.
	GetProjectMasterRef(projectID string) VolumeRef
}

// WorkerSpec describes one ephemeral per-work-item worker runtime: a fresh
// VM booted from Image with a private clone of the warm repo state drive
// (MasterDrive) and a private clone of the repo secrets drive (SecretsDrive).
type WorkerSpec struct {
	WorkItemID string
	// RunID is the ID of the worker's run (WorkerRun.ID, FLOW_WORKER_RUN_ID),
	// allocated before the first try to start it; see QueuedSpawn.RunID.
	RunID string
	// SpawnAttemptID is the opaque attempt of this spawn, new on every VM
	// create (FLOW_SPAWN_ATTEMPT_ID).
	SpawnAttemptID string
	// BeforeStart, if set, is called by the launcher right before it starts a
	// worker it created, so before the worker can call Flow, with the place of
	// the worker. It is called again if the start then moves to another node, and
	// not for a worker that is running already.
	BeforeStart func(context.Context, WorkerPlacement)
	// TraceAttemptID is the worker trace attempt of this spawn (empty: none).
	// Flow sets it; it is never part of the env a config supplies.
	TraceAttemptID string
	// SecretFiles are files for this one run. Only a SecretFileLauncher supports
	// them. They are never stored, audited or logged.
	SecretFiles []SecretFile
	InstanceID  string
	// ProjectID is the project the worker is for.
	ProjectID string
	// TeamID is the team the worker is for: Hive's ID once it is launched, if
	// Hive could tell.
	TeamID string
	// Resources says which shares and drives the worker may use. The Nexus
	// launcher checks Shares, MasterDrive and SecretsDrive against it before it
	// creates anything, and refuses all of them if it is nil.
	Resources *WorkerResources
	// MasterDrive and SecretsDrive each are a drive's name or ID.
	MasterDrive  string
	SecretsDrive string
	// AllowLiveMaster permits cloning MasterDrive while a running VM holds
	// it read-write. Such a clone is only crash-consistent. SecretsDrive is
	// never cloned live.
	AllowLiveMaster bool
	// NodeURL pins placement to one configured runtime node, and NodeURLs limits
	// it to several; at most one of them is set. With neither, every configured
	// node is a candidate. The launcher picks the first candidate that has the
	// drives and room. With KeepWorkspace, WorkspaceNode is the only candidate,
	// whatever these say.
	NodeURL  string
	NodeURLs []string
	Image    string
	Env      map[string]string
	// Shares names the Nexus host shares to attach. They come from the instance's
	// runtime config, which replaces the daemon's default list. Whether a share
	// is read-only or writable is set on the share in Nexus.
	Shares []string
	// NetworkID names the runtime network (ID or name) the worker joins;
	// empty leaves it on the runtime's default network.
	NetworkID string
	// AgentProvider names the agent provider the worker uses, if any.
	AgentProvider string
	// AgentProviderID and AgentProviderGeneration say whose key, and which one,
	// the worker gets.
	AgentProviderID         string
	AgentProviderGeneration int64
	// KeepWorkspace starts the worker in the workspace that an earlier worker of
	// the item left. Only a WorkerReleaser supports it. A launcher with several
	// nodes returns ErrWorkspaceLost when that workspace is gone.
	KeepWorkspace bool
	// WorkspaceNode is the node of that earlier worker, and so of its workspace.
	WorkspaceNode string
	// ExcludedCandidates are routing candidate IDs that ran out of quota for
	// this item; routing skips them. Once routed it also has Routing.NoImage.
	// Launchers ignore it.
	ExcludedCandidates []string
	// ReadmittedCandidates counts the times a candidate left ExcludedCandidates
	// because it had quota again while the start waited for an image. They still
	// count towards the limit of failovers in a row. Launchers ignore it.
	ReadmittedCandidates int
	// SignInShares are the accounts that turned out to need a sign-in; routing
	// skips their candidates. Launchers ignore it.
	SignInShares SignInShares
	// CredentialShare is the entry of Shares that is the chosen account's folder
	// of the parent auth share, if any. A launcher returns
	// ErrCredentialShareRefused when that folder does not exist.
	CredentialShare string
	// ProfileShare is the entry of Shares that the implicit team rule allows, if
	// any: Hive named it for the chosen candidate, and it has no owner record (see
	// WorkerResources.WithProfileShare). Launchers ignore it.
	ProfileShare string
	// HiveAccounts means that the worker's account is chosen from Hive's
	// candidates once its keys are minted (local mode). Launchers ignore it.
	HiveAccounts bool
	// Account is the Hive account the worker runs on, nil for every other
	// worker. Only an AccountLauncher supports it.
	Account *WorkerAccount
	// Routing is the candidate routing chose, nil without routing. Launchers
	// ignore it.
	Routing *WorkerRouting
	// Secrets are files only the worker can read. Only the local runtime
	// supports them.
	Secrets []WorkerSecret
	// HostGateway makes the host reachable as host.docker.internal on the
	// local runtime.
	HostGateway bool
	// SignIn mounts a sign-in provider's volume; nil for every other worker.
	// Only the local runtime supports it.
	SignIn *WorkerSignIn
	// RemoteDevices are the devices Nexus leases to the worker VM, with
	// resolved owners; empty for most workers. Only Nexus supports them.
	RemoteDevices []RemoteDeviceSelector
	// Principal is the Hive agent the worker runs as. Nexus checks
	// device:use for it; it is only set with RemoteDevices.
	Principal string
	WorkerRoot
	WorkerSizing
}

// WillStart calls BeforeStart if it is set.
func (s WorkerSpec) WillStart(ctx context.Context, at WorkerPlacement) {
	if s.BeforeStart != nil {
		s.BeforeStart(ctx, at)
	}
}

// WorkerRoot lets a worker VM's image start as root. Nexus refuses such an image
// without it. Only Nexus uses it.
type WorkerRoot struct {
	AllowRoot bool `json:"allow_root,omitempty"`
	// AllowRootReason says why, for the audit logs of Flow and Nexus.
	AllowRootReason string `json:"allow_root_reason,omitempty"`
}

// Validate requires AllowRoot and a reason to be set together, as Nexus does.
func (r WorkerRoot) Validate() error {
	hasReason := strings.TrimSpace(r.AllowRootReason) != ""
	switch {
	case r.AllowRoot && !hasReason:
		return fmt.Errorf("allow_root needs an allow_root_reason: %w", ErrValidation)
	case !r.AllowRoot && hasReason:
		return fmt.Errorf("allow_root_reason is set but allow_root is not true: %w", ErrValidation)
	}
	return nil
}

// WorkerSignIn says how a worker of a sign-in provider mounts its sign-in. The
// runtime never reads what is in the volumes.
type WorkerSignIn struct {
	// Volume is the provider's sign-in volume, shared by all of its workers and
	// mounted writable at Mount, so that the vendor's CLI can refresh it.
	Volume string
	Mount  string
	// IsolatedSubfolders, relative to Mount, each get a fresh volume of their
	// own per worker, writable by the worker's user and removed with the
	// worker.
	IsolatedSubfolders []string
}

// SignInVolumeManager is an optional WorkerLauncher extension for runtimes
// that keep sign-in volumes.
type SignInVolumeManager interface {
	// CreateSignInVolume creates providerID's sign-in volume, writable by the
	// worker image's user at signIn.Mount. It succeeds if the volume exists.
	CreateSignInVolume(ctx context.Context, providerID string, signIn WorkerSignIn) error
	// CheckSignInVolumeUnused returns ErrHasDependencies while a container
	// uses the volume.
	CheckSignInVolumeUnused(ctx context.Context, volume string) error
	// RemoveSignInVolume removes the volume. It succeeds if there is none, and
	// returns ErrHasDependencies while a container uses it.
	RemoveSignInVolume(ctx context.Context, volume string) error
}

// WorkerSecretsDir is where a local worker's secret files are.
const WorkerSecretsDir = "/run/workfort"

// WorkerSecret is one secret file of a worker.
type WorkerSecret struct {
	Path string // absolute, below WorkerSecretsDir
	Data Secret
}

// WorkerSizing holds the optional resource and lifetime limits of a worker.
// A zero value leaves that setting to the runtime's own default.
type WorkerSizing struct {
	Cores     int    `json:"cores,omitempty"`
	MemoryGiB int    `json:"memory_gib,omitempty"`
	RootSize  string `json:"root_size,omitempty"` // e.g. "10G"
	// IdleTimeoutSec and MaxDurationSec let the runtime reap the worker.
	IdleTimeoutSec int `json:"idle_timeout_sec,omitempty"`
	MaxDurationSec int `json:"max_duration_sec,omitempty"`
}

// Override returns s with every setting that o sets replaced by o's.
func (s WorkerSizing) Override(o WorkerSizing) WorkerSizing {
	s.Cores = cmp.Or(o.Cores, s.Cores)
	s.MemoryGiB = cmp.Or(o.MemoryGiB, s.MemoryGiB)
	s.RootSize = cmp.Or(o.RootSize, s.RootSize)
	s.IdleTimeoutSec = cmp.Or(o.IdleTimeoutSec, s.IdleTimeoutSec)
	s.MaxDurationSec = cmp.Or(o.MaxDurationSec, s.MaxDurationSec)
	return s
}

// Validate rejects negative limits with ErrValidation.
func (s WorkerSizing) Validate() error {
	for _, f := range []struct {
		name  string
		value int
	}{
		{"cores", s.Cores},
		{"memory_gib", s.MemoryGiB},
		{"idle_timeout_sec", s.IdleTimeoutSec},
		{"max_duration_sec", s.MaxDurationSec},
	} {
		if f.value < 0 {
			return fmt.Errorf("worker %s must not be negative (got %d): %w", f.name, f.value, ErrValidation)
		}
	}
	return nil
}

// WorkerHandle identifies a running worker. Names are deterministic per work
// item so teardown never depends on persisted handles.
type WorkerHandle struct {
	VMName       string `json:"vm_name"`
	VMID         string `json:"vm_id"`
	Node         string `json:"node"`
	WorkDrive    string `json:"work_drive"`
	SecretsDrive string `json:"secrets_drive"`
	// SecretsSourceDriveID is the drive that SecretsDrive was cloned from, and
	// SecretsCloneDriveID the ID of SecretsDrive. Either is empty if unknown: a
	// worker that was already running does not tell its source.
	SecretsSourceDriveID string `json:"secrets_source_drive_id,omitempty"`
	SecretsCloneDriveID  string `json:"secrets_clone_drive_id,omitempty"`
	// RolledBackClones are the secrets clones of tries on other nodes that
	// failed before this worker started.
	RolledBackClones []SecretsClone `json:"rolled_back_clones,omitempty"`
	// WorkerRoot is what the VM was created with.
	WorkerRoot
	// RemoteDevices are the leases Nexus reported for the worker's remote
	// devices.
	RemoteDevices []RemoteDeviceLease `json:"remote_devices,omitempty"`
	// CandidateID and CredentialRef are the routing candidate and the account of
	// a worker that was already running on an account from Hive (see
	// AccountLauncher).
	CandidateID   string `json:"candidate_id,omitempty"`
	CredentialRef string `json:"credential_ref,omitempty"`
}

// SecretsClone is a worker's private clone of a secrets drive, and what became
// of it. IDs and the VM are empty if unknown.
type SecretsClone struct {
	SourceDriveID string `json:"secrets_source_drive_id,omitempty"`
	Drive         string `json:"secrets_clone_drive"`
	DriveID       string `json:"secrets_clone_drive_id,omitempty"`
	Node          string `json:"node,omitempty"`
	VMName        string `json:"vm_name,omitempty"`
	VMID          string `json:"vm_id,omitempty"`
	// Deleted means that the runtime confirmed the clone deleted or already
	// gone. Otherwise it may still exist.
	Deleted bool `json:"secrets_clone_deleted"`
}

// WorkerSpawnError is a failed start that had cloned the secrets drive. Clones
// has one entry per node on which it did.
type WorkerSpawnError struct {
	Clones []SecretsClone
	Err    error
}

func (e *WorkerSpawnError) Error() string { return e.Err.Error() }
func (e *WorkerSpawnError) Unwrap() error { return e.Err }

// WorkerLauncher spawns and tears down ephemeral per-work-item workers. It is
// deliberately separate from the seven-method RuntimeDriver port so the agent
// pool contract stays stable. Both methods are idempotent: SpawnWorker returns
// the existing worker when one is already running for the item (and otherwise
// calls WorkerSpec.WillStart before it starts one), and
// TeardownWorker succeeds when nothing is left to remove.
type WorkerLauncher interface {
	SpawnWorker(ctx context.Context, spec WorkerSpec) (WorkerHandle, error)
	TeardownWorker(ctx context.Context, workItemID, nodeURL string) error
}

// WorkerDriveResolver is an optional WorkerLauncher extension for runtimes whose
// drives can be given by name or ID. WorkerDriveName returns the name of the
// drive on nodeURL or, if that is empty, on the first node that has it. The
// error is ErrNotFound only if every node said that it has no such drive, and
// ErrValidation if nodeURL is not a node of the runtime.
type WorkerDriveResolver interface {
	WorkerDriveName(ctx context.Context, ref, nodeURL string) (string, error)
}

// WorkerNodeLister is an optional WorkerLauncher extension for runtimes with
// nodes. WorkerNodes returns the configured ones, as WorkerHandle.Node names them.
type WorkerNodeLister interface {
	WorkerNodes() []string
}

// WorkerReleaser is an optional WorkerLauncher extension for runtimes that can
// remove a worker without its workspace. ReleaseWorker is idempotent.
type WorkerReleaser interface {
	ReleaseWorker(ctx context.Context, workItemID, nodeURL string) error
}

// WorkerCleanupReporter is an optional WorkerLauncher extension for runtimes that
// clone the secrets drive. RemoveWorker is TeardownWorker or, with keepWorkspace,
// ReleaseWorker, and also reports on the removal of the clone. The report is
// valid with an error too, and nil only without a work item.
type WorkerCleanupReporter interface {
	RemoveWorker(ctx context.Context, workItemID, nodeURL string, keepWorkspace bool) (*SecretsClone, error)
}

// WorkerStopGrace is how long a worker may take to end after it was asked to
// stop, before the runtime kills it.
const WorkerStopGrace = 10 * time.Second

// An operator's stop or restart can hit a worker with unpushed work, which it
// saves to its WipBranch when it is asked to stop. Adjutant takes up to 45
// seconds for that, so the grace of such a stop has a lower bound.
const (
	DefaultWorkerSaveGrace = 90 * time.Second
	MinWorkerSaveGrace     = 60 * time.Second
	MaxWorkerSaveGrace     = 5 * time.Minute
)

// ValidateWorkerSaveGrace rejects a grace out of bounds with ErrValidation.
func ValidateWorkerSaveGrace(d time.Duration) error {
	if d < MinWorkerSaveGrace || d > MaxWorkerSaveGrace {
		return fmt.Errorf("worker stop grace must be between %s and %s (got %s): %w", MinWorkerSaveGrace, MaxWorkerSaveGrace, d, ErrValidation)
	}
	return nil
}

// WipBranch is the branch a worker saves its unpushed work to when it is
// stopped before it handed in.
func WipBranch(workItemID string) string { return "wip/" + workItemID }

// WorkerStopper is an optional WorkerLauncher extension for runtimes that keep
// a stopped worker, and with it the log, until it is removed.
type WorkerStopper interface {
	// StopWorker asks the worker to stop and returns once it has stopped, or was
	// killed after grace. It removes nothing. It succeeds if the worker
	// had stopped already, and returns ErrNotFound if there is none.
	StopWorker(ctx context.Context, workItemID, nodeURL string, grace time.Duration) error
}

// ProviderTester is an optional WorkerLauncher extension for runtimes that can
// test an agent provider with a worker image. Test containers are not workers:
// they take no worker slot and no WorkerLauncher method touches them.
type ProviderTester interface {
	// TestProvider runs the image's provider test and returns its exit code. It
	// uses only the spec's Image, Env, Secrets, NetworkID, HostGateway, sizing,
	// AgentProvider and SignIn; the last two decide the runtime. The error is ErrProviderTestTimeout if the test runs longer than
	// limit or ctx reaches its deadline. Whatever is left when it returns is
	// removed in the background.
	TestProvider(ctx context.Context, spec WorkerSpec, limit time.Duration) (exitCode int, err error)
	// SweepProviderTests removes what earlier tests left behind, for example
	// because Flow was stopped. It leaves running tests alone.
	SweepProviderTests(ctx context.Context) error
}

// WorkerExitSignInRejected is the exit code of a worker whose model provider
// refused its API key or sign-in.
const WorkerExitSignInRejected = 77

// WorkerExitLimitReached is the exit code of a worker that stopped because its
// account's rate limit or quota is used up. Its work is not handed in.
const WorkerExitLimitReached = 80

// IdentityProvider resolves agents and roles from an external identity service.
// It is an optional dependency — if nil, role checks are skipped.
type IdentityProvider interface {
	// ResolveAgent returns the agent with their current role assignments.
	ResolveAgent(ctx context.Context, agentID string) (*IdentityAgent, error)

	// ResolveRole returns the role record for the given role ID.
	ResolveRole(ctx context.Context, roleID string) (*IdentityRole, error)

	// GetTeamMembers returns all agents belonging to the given team.
	GetTeamMembers(ctx context.Context, teamID string) ([]IdentityAgent, error)

	// GetAgentRoles returns the roles assigned to the given agent.
	GetAgentRoles(ctx context.Context, agentID string) ([]IdentityRole, error)
}

// ConfigKind is a kind of object that config files declare and "flow config
// apply" deploys.
type ConfigKind string

// The kinds config files deploy (the policy has its own revision history).
const (
	ConfigKindProject    ConfigKind = "project"
	ConfigKindVocabulary ConfigKind = "vocabulary"
	ConfigKindTemplate   ConfigKind = "template"
	ConfigKindInstance   ConfigKind = "instance"
)

// ConfigObjectStore holds the writes config as code needs beyond the
// per-kind stores.
type ConfigObjectStore interface {
	// UpdateVocabulary replaces a vocabulary's name, description, release
	// event, key (when non-empty) and events.
	UpdateVocabulary(ctx context.Context, v *Vocabulary) error
	// DeleteVocabulary deletes a vocabulary and its events. It fails with
	// ErrHasDependencies while a project uses it.
	DeleteVocabulary(ctx context.Context, id string) error
	// DeleteInstance deletes a workflow instance and its integration
	// configs. It fails with ErrHasDependencies while the instance has work
	// items, so no item is ever orphaned.
	DeleteInstance(ctx context.Context, id string) error
}

// ConfigDeploymentStore records which objects were deployed from config
// files. Hand edits of such objects need policy:operate.
type ConfigDeploymentStore interface {
	// MarkConfigDeployed marks an object as deployed from files, by actor,
	// now. Marking again updates the time and actor.
	MarkConfigDeployed(ctx context.Context, kind ConfigKind, objectID, actor string) error
	// IsConfigDeployed reports whether an object is marked.
	IsConfigDeployed(ctx context.Context, kind ConfigKind, objectID string) (bool, error)
	// UnmarkConfigDeployed removes the mark (when the object is deleted).
	UnmarkConfigDeployed(ctx context.Context, kind ConfigKind, objectID string) error
}
