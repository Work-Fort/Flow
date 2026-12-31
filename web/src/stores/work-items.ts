// SPDX-License-Identifier: Apache-2.0
import { createResource } from '../lib/resource';
import { flowAPI } from '../client';
import type { SharkfinLink } from './media';

export type Priority = 'critical' | 'high' | 'normal' | 'low';
export const PRIORITIES: readonly Priority[] = ['critical', 'high', 'normal', 'low'];

export type Bucket = 'backlog' | 'icebox';
export type Horizon = 'active' | 'planned' | 'unassigned' | 'completed' | 'icebox';

export interface ExternalLink {
  id: string;
  work_item_id: string;
  service_type: string;
  adapter: string;
  external_id: string;
  url?: string;
}

export interface WorkItem {
  id: string;
  instance_id: string;
  title: string;
  description: string;
  current_step_id: string;
  assigned_agent_id?: string;
  priority: string;
  fields?: Record<string, unknown> | null;
  /** Sorted; absent when there are none. */
  tags?: string[];
  external_links?: ExternalLink[];
  /** The only PR head Flow may merge (read-only; set by approval). */
  approved_commit?: string;
  /** Milestone the item is planned in; absent when unassigned. */
  milestone_id?: string;
  bucket?: Bucket;
  /** Order within the item's milestone and bucket, ascending. */
  rank?: number;
  /** Stack band; only set by instance listings. */
  horizon?: Horizon;
  /** Linked Sharkfin message (GET /v1/items/{id} only). */
  sharkfin?: SharkfinLink;
  /** Whether the caller may change the item (GET /v1/items/{id} only). */
  can_write?: boolean;
  /** IDs of the open items blocking this one (GET /v1/items/{id} only). */
  blocked_by?: string[];
  /** Whether the caller may comment and attach files (GET /v1/items/{id} only). */
  can_comment?: boolean;
  created_at: string;
  updated_at: string;
}

export interface WorkItemHistoryEntry {
  id: string;
  work_item_id: string;
  from_step_id: string;
  to_step_id: string;
  transition_id: string;
  triggered_by: string;
  /** Another actor the client named; not verified. */
  on_behalf_of?: string;
  reason?: string;
  /** Markdown report sent with the transition (a worker's hand-in report), redacted. */
  report?: string;
  timestamp: string;
}

/** Where a work item sits in the plan. At most one of rank/before/after. */
export interface PlacementBody {
  /** Milestone to plan the item in; on PATCH, an empty string unassigns it. */
  milestone_id?: string;
  bucket?: Bucket;
  rank?: number;
  before_item_id?: string;
  after_item_id?: string;
}

export interface CreateWorkItemBody extends PlacementBody {
  title: string;
  description?: string;
  priority?: Priority;
  assigned_agent_id?: string;
  tags?: string[];
  fields?: Record<string, unknown>;
}

export interface ListItemsQuery {
  milestone_id?: string;
  bucket?: Bucket;
  horizon?: 'active' | 'planned' | 'unassigned' | 'icebox' | 'all';
  include_icebox?: boolean;
}

export interface PatchWorkItemBody extends PlacementBody {
  title?: string;
  description?: string;
  priority?: Priority;
  assigned_agent_id?: string;
  /** Replaces all tags. */
  tags?: string[];
  /** Per-key merge; a `null` value deletes the key. */
  fields_patch?: Record<string, unknown>;
  expected_updated_at?: string;
}

const enc = encodeURIComponent;

export const workItemsAPI = {
  listByInstance: (instanceId: string, q: ListItemsQuery = {}) => {
    const params = new URLSearchParams();
    if (q.milestone_id) params.set('milestone_id', q.milestone_id);
    if (q.bucket) params.set('bucket', q.bucket);
    if (q.horizon) params.set('horizon', q.horizon);
    if (q.include_icebox) params.set('include_icebox', 'true');
    const qs = params.toString();
    return flowAPI.get<WorkItem[]>(`/v1/instances/${enc(instanceId)}/items${qs ? `?${qs}` : ''}`);
  },
  get: (id: string) => flowAPI.get<WorkItem>(`/v1/items/${enc(id)}`),
  create: (instanceId: string, body: CreateWorkItemBody) =>
    flowAPI.post<WorkItem>(`/v1/instances/${enc(instanceId)}/items`, body),
  patch: (id: string, body: PatchWorkItemBody) => flowAPI.patch<WorkItem>(`/v1/items/${enc(id)}`, body),
  /** Moves an item between milestones/buckets or within its group. */
  place: (id: string, body: PlacementBody) => flowAPI.patch<WorkItem>(`/v1/items/${enc(id)}`, body),
  transition: (id: string, transitionId: string, reason?: string) =>
    flowAPI.post<WorkItem>(`/v1/items/${enc(id)}/transition`, { transition_id: transitionId, reason: reason || undefined }),
  /**
   * Approves a gate. A non-empty `fieldsPatch` is merged onto the item's fields
   * (null deletes a key) atomically before it advances. `subjectDigest` is the
   * digest of the gate's approval subject, as the approver saw it.
   */
  approve: (id: string, comment?: string, fieldsPatch?: Record<string, unknown>, subjectDigest?: string) =>
    flowAPI.post<WorkItem>(`/v1/items/${enc(id)}/approve`, {
      comment: comment || undefined,
      fields_patch: fieldsPatch && Object.keys(fieldsPatch).length > 0 ? fieldsPatch : undefined,
      subject_digest: subjectDigest || undefined,
    }),
  reject: (id: string, comment?: string) =>
    flowAPI.post<WorkItem>(`/v1/items/${enc(id)}/reject`, { comment: comment || undefined }),
  history: (id: string) => flowAPI.get<WorkItemHistoryEntry[]>(`/v1/items/${enc(id)}/history`),
  links: (id: string) => flowAPI.get<ExternalLink[]>(`/v1/items/${enc(id)}/links`),
};

export function createWorkItemsStore(projectId: () => string | null) {
  const [workItems, { refetch }] = createResource(
    () => projectId() ?? undefined,
    (id) => flowAPI.get<WorkItem[]>(`/v1/projects/${id}/work-items`)
  );
  return { workItems, refetch };
}

export function createWorkItemHistoryStore(itemId: () => string | null, version?: () => unknown) {
  const [history, { refetch }] = createResource(
    () => {
      const id = itemId();
      if (!id) return undefined;
      return { id, v: version?.() };
    },
    (src) => workItemsAPI.history(src.id)
  );
  return { history, refetch };
}

/** Builds the canonical deep-link path for a work item (matches POST /v1/refs). */
export function workItemPath(id: string, projectId?: string | null): string {
  const base = `/flow/work-items/${encodeURIComponent(id)}`;
  return projectId ? `${base}?project_id=${encodeURIComponent(projectId)}` : base;
}
