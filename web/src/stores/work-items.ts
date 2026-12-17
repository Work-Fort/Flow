// SPDX-License-Identifier: Apache-2.0
import { createResource } from '../lib/resource';
import { flowAPI } from '../client';

export type Priority = 'critical' | 'high' | 'normal' | 'low';
export const PRIORITIES: readonly Priority[] = ['critical', 'high', 'normal', 'low'];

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
  external_links?: ExternalLink[];
  /** The only PR head Flow may merge (read-only; set by approval). */
  approved_commit?: string;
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
  reason?: string;
  timestamp: string;
}

export interface CreateWorkItemBody {
  title: string;
  description?: string;
  priority?: Priority;
  assigned_agent_id?: string;
  fields?: Record<string, unknown>;
}

export interface PatchWorkItemBody {
  title?: string;
  description?: string;
  priority?: Priority;
  assigned_agent_id?: string;
  /** Per-key merge; a `null` value deletes the key. */
  fields_patch?: Record<string, unknown>;
  expected_updated_at?: string;
}

const enc = encodeURIComponent;

export const workItemsAPI = {
  listByInstance: (instanceId: string) => flowAPI.get<WorkItem[]>(`/v1/instances/${enc(instanceId)}/items`),
  get: (id: string) => flowAPI.get<WorkItem>(`/v1/items/${enc(id)}`),
  create: (instanceId: string, body: CreateWorkItemBody) =>
    flowAPI.post<WorkItem>(`/v1/instances/${enc(instanceId)}/items`, body),
  patch: (id: string, body: PatchWorkItemBody) => flowAPI.patch<WorkItem>(`/v1/items/${enc(id)}`, body),
  transition: (id: string, transitionId: string, reason?: string) =>
    flowAPI.post<WorkItem>(`/v1/items/${enc(id)}/transition`, { transition_id: transitionId, reason: reason || undefined }),
  approve: (id: string, comment?: string) =>
    flowAPI.post<WorkItem>(`/v1/items/${enc(id)}/approve`, { comment: comment || undefined }),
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
