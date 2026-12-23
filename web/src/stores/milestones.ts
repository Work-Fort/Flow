// SPDX-License-Identifier: Apache-2.0
// Milestones: ordered planning horizons per project, team or org scope.
// Active milestones sit above the active cutline in rank order (#1, #2, ...),
// planned ones below it.
import { flowAPI } from '../client';
import type { Instance } from './instances';
import type { WorkItem } from './work-items';

export type MilestoneScopeType = 'project' | 'team' | 'org';
export type MilestoneStatus = 'active' | 'planned' | 'completed';

export const ORG_SCOPE_ID = 'default';

export interface Milestone {
  id: string;
  key: string;
  name: string;
  description: string;
  scope_type: MilestoneScopeType;
  scope_id: string;
  status: MilestoneStatus;
  /** 1-based rank among the scope's milestones of the same status; 0 when completed. */
  position: number;
  target_date?: string;
  completed_at?: string;
  created_at: string;
  updated_at: string;
}

export interface MilestoneCompletion {
  milestone: Milestone;
  carry_over_milestone_id?: string;
  carried_items: number;
  promoted_milestone_id?: string;
}

/** The readable milestones directly linked below and above a milestone. */
export interface MilestoneLinks {
  children: Milestone[] | null;
  parents: Milestone[] | null;
}

export interface MilestoneFilter {
  scope_type?: MilestoneScopeType;
  scope_id?: string;
  status?: MilestoneStatus;
}

export interface CreateMilestoneBody {
  key: string;
  name: string;
  description?: string;
  scope_type: MilestoneScopeType;
  scope_id?: string;
  status?: 'planned' | 'active';
  target_date?: string;
}

export interface PatchMilestoneBody {
  key?: string;
  name?: string;
  description?: string;
  target_date?: string;
  clear_target_date?: boolean;
}

export interface CompleteMilestoneBody {
  /** Receives the open items; omit for the server default (next active, else first planned, else unassigned). */
  carry_over_milestone_id?: string;
  /** Omit: promote only when no active milestone remains; true: always; false: never. */
  promote_next?: boolean;
}

export interface ReorderMilestonesBody {
  scope_type: MilestoneScopeType;
  scope_id?: string;
  status?: 'active' | 'planned';
  milestone_ids: string[];
}

const enc = encodeURIComponent;

function query(params: Record<string, string | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v) q.set(k, v);
  const s = q.toString();
  return s ? `?${s}` : '';
}

export const milestonesAPI = {
  list: (f: MilestoneFilter = {}) => flowAPI.get<Milestone[]>(`/v1/milestones${query({ ...f })}`),
  get: (id: string) => flowAPI.get<Milestone>(`/v1/milestones/${enc(id)}`),
  create: (body: CreateMilestoneBody) => flowAPI.post<Milestone>('/v1/milestones', body),
  patch: (id: string, body: PatchMilestoneBody) => flowAPI.patch<Milestone>(`/v1/milestones/${enc(id)}`, body),
  delete: (id: string) => flowAPI.delete<void>(`/v1/milestones/${enc(id)}`),
  /** Activates (or re-ranks) a milestone; omit position to append it as the lowest-ranked active one. */
  activate: (id: string, position?: number) =>
    flowAPI.post<Milestone>(`/v1/milestones/${enc(id)}/activate`, position ? { position } : {}),
  complete: (id: string, body: CompleteMilestoneBody = {}) =>
    flowAPI.post<MilestoneCompletion>(`/v1/milestones/${enc(id)}/complete`, body),
  reorder: (body: ReorderMilestonesBody) => flowAPI.post<Milestone[]>('/v1/milestones/reorder', body),
  /** Items by rank, with those of every milestone linked below unless `includeLinked` is false. */
  items: (id: string, opts: { includeLinked?: boolean } = {}) =>
    flowAPI.get<WorkItem[]>(`/v1/milestones/${enc(id)}/items${opts.includeLinked === undefined ? '' : `?include_linked=${opts.includeLinked}`}`),
  links: (id: string) => flowAPI.get<MilestoneLinks>(`/v1/milestones/${enc(id)}/links`),
  /** Links `childId` below `id`: its items roll up into `id`. */
  link: (id: string, childId: string) => flowAPI.post<MilestoneLinks>(`/v1/milestones/${enc(id)}/links`, { child_milestone_id: childId }),
  unlink: (id: string, childId: string) => flowAPI.delete<void>(`/v1/milestones/${enc(id)}/links/${enc(childId)}`),
};

const STATUS_ORDER: Record<string, number> = { active: 0, planned: 1, completed: 2 };
const SCOPE_ORDER: Record<string, number> = { project: 0, team: 1, org: 2 };

/**
 * Stack order across scopes: active, then planned, then completed; each by
 * position (completed: newest first). Ties across scopes break by scope type
 * then id, matching the server's item stack.
 */
export function compareMilestones(a: Milestone, b: Milestone): number {
  const s = (STATUS_ORDER[a.status] ?? 3) - (STATUS_ORDER[b.status] ?? 3);
  if (s !== 0) return s;
  if (a.status === 'completed') return (b.completed_at ?? '').localeCompare(a.completed_at ?? '') || a.id.localeCompare(b.id);
  return a.position - b.position || a.scope_type.localeCompare(b.scope_type) || a.id.localeCompare(b.id);
}

export function sortMilestones(list: Milestone[]): Milestone[] {
  return [...list].sort(compareMilestones);
}

/** Every scope whose milestones may hold items of `inst`. */
export function instanceScopes(inst: Pick<Instance, 'project_id' | 'team_id'>): { scope_type: MilestoneScopeType; scope_id: string }[] {
  const scopes: { scope_type: MilestoneScopeType; scope_id: string }[] = [];
  if (inst.project_id) scopes.push({ scope_type: 'project', scope_id: inst.project_id });
  if (inst.team_id) scopes.push({ scope_type: 'team', scope_id: inst.team_id });
  scopes.push({ scope_type: 'org', scope_id: ORG_SCOPE_ID });
  return scopes;
}

/**
 * Lists the milestones that accept items of `inst` (its project, its team and
 * the org), in stack order. A scope that fails to load is skipped so a
 * missing permission never blocks the workspace.
 */
export async function fetchInstanceMilestones(inst: Pick<Instance, 'project_id' | 'team_id'> | null | undefined): Promise<Milestone[]> {
  if (!inst) return [];
  const lists = await Promise.all(
    instanceScopes(inst).map((s) => milestonesAPI.list(s).catch(() => [] as Milestone[]))
  );
  const seen = new Set<string>();
  const all: Milestone[] = [];
  for (const m of lists.flat()) {
    if (!m || seen.has(m.id)) continue;
    seen.add(m.id);
    all.push(m);
  }
  return sortMilestones(all);
}

export function scopeLabel(m: Pick<Milestone, 'scope_type'>): string {
  return m.scope_type === 'org' ? 'org' : m.scope_type;
}

/** "#1 Name" for active milestones, the bare name otherwise. */
export function milestoneLabel(m: Milestone): string {
  return m.status === 'active' && m.position > 0 ? `#${m.position} ${m.name}` : m.name;
}

/** Returns `ids` with `id` moved by `delta` places (clamped), or null when it cannot move. */
export function moveId(ids: string[], id: string, delta: number): string[] | null {
  const from = ids.indexOf(id);
  if (from < 0) return null;
  const to = Math.max(0, Math.min(ids.length - 1, from + delta));
  if (to === from) return null;
  const next = [...ids];
  next.splice(from, 1);
  next.splice(to, 0, id);
  return next;
}

/** A milestone key derived from a display name ("Beta 2" → "beta-2"). */
export function suggestKey(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[^a-z0-9]+/, '')
    .replace(/-+$/, '')
    .slice(0, 63);
}
