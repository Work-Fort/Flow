// SPDX-License-Identifier: Apache-2.0
// Planning helpers: the default stack (active milestones, the active
// cutline, planned milestones, unassigned backlog, icebox), the
// below-cutline cue and the icebox start guard.
import type { Milestone } from '../stores/milestones';
import type { Template, Transition } from '../stores/templates';
import { isBlockedStep } from './blocked-step';
import type { Horizon, PlacementBody, WorkItem } from '../stores/work-items';

/** Mirrors the server's icebox start guard (internal/workflow/milestones.go). */
export const IN_PROGRESS_STEP_KEY = 'in_progress';
export const IN_PROGRESS_STEP_ID = 'stp_df_in_progress';

/** The item's stack band, from the listing when present, else from its milestone. */
export function itemHorizon(item: WorkItem, milestones: Milestone[] | Map<string, Milestone>): Horizon {
  if (item.horizon) return item.horizon;
  if (item.bucket === 'icebox') return 'icebox';
  if (!item.milestone_id) return 'unassigned';
  const m = milestones instanceof Map ? milestones.get(item.milestone_id) : milestones.find((x) => x.id === item.milestone_id);
  if (!m) return 'unassigned';
  return m.status;
}

export function isAboveCutline(h: Horizon): boolean {
  return h === 'active';
}

/** Whether moving into `stepId` starts work (the step the icebox guard protects). */
export function isStartStep(template: Template | null | undefined, stepId: string): boolean {
  if (stepId === IN_PROGRESS_STEP_ID) return true;
  return (template?.steps ?? []).some((s) => s.id === stepId && s.key === IN_PROGRESS_STEP_KEY);
}

export function isStartTransition(template: Template | null | undefined, tr: Pick<Transition, 'to_step_id'>): boolean {
  return isStartStep(template, tr.to_step_id);
}

/**
 * Whether work on the item has started: it has left the template's first
 * step and is not in a terminal step (one without outgoing transitions) or
 * blocked.
 */
export function isStarted(template: Template | null | undefined, item: Pick<WorkItem, 'current_step_id'>): boolean {
  const steps = template?.steps ?? [];
  if (steps.length === 0) return false;
  if (isStartStep(template, item.current_step_id)) return true;
  const first = steps.reduce((a, b) => (b.position < a.position ? b : a));
  if (item.current_step_id === first.id || isBlockedStep(item.current_step_id)) return false;
  return (template?.transitions ?? []).some((tr) => tr.from_step_id === item.current_step_id);
}

/**
 * Started work sitting below the active cutline (planned or unassigned).
 * Without an active milestone there is no cutline to be below.
 */
export function isBelowCutlineStarted(
  template: Template | null | undefined,
  item: WorkItem,
  milestones: Milestone[] | Map<string, Milestone>
): boolean {
  if (![...milestones.values()].some((m) => m.status === 'active')) return false;
  const h = itemHorizon(item, milestones);
  return (h === 'planned' || h === 'unassigned') && isStarted(template, item);
}

/** Whether `stepId` is terminal: it has no outgoing transitions. */
export function isTerminalStep(template: Template | null | undefined, stepId: string): boolean {
  return !(template?.transitions ?? []).some((tr) => tr.from_step_id === stepId);
}

/** Orders items by rank, then creation time, then id. */
export function compareRank(a: WorkItem, b: WorkItem): number {
  return (a.rank ?? 0) - (b.rank ?? 0) || a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id);
}

/** Group key of an item's ranking group: its milestone and bucket. */
export function groupKey(item: Pick<WorkItem, 'milestone_id' | 'bucket'>): string {
  if (item.bucket === 'icebox') return 'icebox';
  return item.milestone_id ? `m:${item.milestone_id}` : 'unassigned';
}

export type StackSectionKind = 'milestone' | 'cutline' | 'unassigned' | 'completed' | 'icebox';

export interface StackSection {
  kind: StackSectionKind;
  id: string;
  milestone?: Milestone;
  items: WorkItem[];
}

/**
 * Builds the default stack: ranked active milestones, the active cutline,
 * planned milestones, unassigned backlog, completed milestones (only when
 * they still hold items), then the icebox.
 */
export function buildStack(items: WorkItem[], milestones: Milestone[]): StackSection[] {
  const byGroup = new Map<string, WorkItem[]>();
  for (const it of items) {
    let key = groupKey(it);
    if (key.startsWith('m:') && !milestones.some((m) => `m:${m.id}` === key)) key = 'unassigned';
    const list = byGroup.get(key) ?? [];
    list.push(it);
    byGroup.set(key, list);
  }
  const take = (key: string) => [...(byGroup.get(key) ?? [])].sort(compareRank);

  const sections: StackSection[] = [];
  const active = milestones.filter((m) => m.status === 'active');
  const planned = milestones.filter((m) => m.status === 'planned');
  const completed = milestones.filter((m) => m.status === 'completed');
  for (const m of active) sections.push({ kind: 'milestone', id: m.id, milestone: m, items: take(`m:${m.id}`) });
  sections.push({ kind: 'cutline', id: 'cutline', items: [] });
  for (const m of planned) sections.push({ kind: 'milestone', id: m.id, milestone: m, items: take(`m:${m.id}`) });
  sections.push({ kind: 'unassigned', id: 'unassigned', items: take('unassigned') });
  const done = completed.flatMap((m) => take(`m:${m.id}`));
  if (done.length > 0) sections.push({ kind: 'completed', id: 'completed', items: done });
  sections.push({ kind: 'icebox', id: 'icebox', items: take('icebox') });
  return sections;
}

/** Placement that moves `item` one place up (-1) or down (+1) within `group`. */
export function rankMove(group: WorkItem[], item: WorkItem, delta: -1 | 1): PlacementBody | null {
  const i = group.findIndex((x) => x.id === item.id);
  const j = i + delta;
  if (i < 0 || j < 0 || j >= group.length) return null;
  return delta < 0 ? { before_item_id: group[j].id } : { after_item_id: group[j].id };
}

/** Placement for "move to milestone" (empty id unassigns). */
export function moveToMilestone(milestoneId: string): PlacementBody {
  return { milestone_id: milestoneId, bucket: 'backlog' };
}
