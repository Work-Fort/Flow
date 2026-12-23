// SPDX-License-Identifier: Apache-2.0
// Pure helpers behind the milestone board: priority order, the lifecycle
// lanes shared by items of different templates, and grouping by workflow or
// project.
import type { Instance } from '../stores/instances';
import { orderedSteps, type Step, type Template } from '../stores/templates';
import type { WorkItem } from '../stores/work-items';
import { compareRank, isTerminalStep } from './planning';

export type MilestoneItemsView = 'kanban' | 'list';
export type MilestoneGrouping = 'priority' | 'workflow' | 'project';

const PRIORITY_ORDER: Record<string, number> = { critical: 0, high: 1, normal: 2, low: 3 };
const priorityRank = (p: string) => PRIORITY_ORDER[p] ?? PRIORITY_ORDER.normal;

/**
 * Orders items by priority (critical first); ties by the rank of their
 * milestone (its index in `milestoneOrder`), then by their rank within it.
 */
export function sortByPriority(items: WorkItem[], milestoneOrder: string[] = []): WorkItem[] {
  const order = new Map(milestoneOrder.map((id, i) => [id, i]));
  const at = (i: WorkItem) => order.get(i.milestone_id ?? '') ?? order.size;
  return [...items].sort((a, b) => priorityRank(a.priority) - priorityRank(b.priority) || at(a) - at(b) || compareRank(a, b));
}

/** A board column: a template step, or a lifecycle stage shared by several templates. */
export type Lane = Pick<Step, 'id' | 'key' | 'name' | 'type'>;

export type LifecycleStage = 'not_started' | 'in_progress' | 'review' | 'done';

export const LIFECYCLE_LANES: Lane[] = [
  { id: 'not_started', key: 'not_started', name: 'Not Started', type: 'task' },
  { id: 'in_progress', key: 'in_progress', name: 'In Progress', type: 'task' },
  { id: 'review', key: 'review', name: 'Review & Gate', type: 'task' },
  { id: 'done', key: 'done', name: 'Done', type: 'task' },
];

/** Steps that wait for someone's check without being gates, at the start of a word ("preview" is not one). */
const REVIEW_STEP = /(^|[^a-z])(review|approv|verif|pr[\s_-]*open)/i;

/**
 * The lifecycle stage of a step. A step the template does not have (or whose
 * template could not be loaded) counts as in progress, never as done.
 */
export function lifecycleStage(template: Template | null | undefined, stepId: string): LifecycleStage {
  const steps = orderedSteps(template);
  const step = steps.find((s) => s.id === stepId);
  if (!step) return 'in_progress';
  if (isTerminalStep(template, stepId)) return 'done';
  if (step.id === steps[0].id) return 'not_started';
  if (step.type === 'gate' || REVIEW_STEP.test(step.key) || REVIEW_STEP.test(step.name)) return 'review';
  return 'in_progress';
}

export interface MilestoneBoard {
  /** Whether the lanes are lifecycle stages instead of one template's steps. */
  lifecycle: boolean;
  lanes: Lane[];
  /** Items per lane ID, in the order given. */
  items: Map<string, WorkItem[]>;
}

/**
 * Lays items out in lanes: the exact steps when all of them follow one
 * template, else the lifecycle stages. Items on a step their template no
 * longer has also get the lifecycle stages, so no item is left out.
 */
export function buildBoard(items: WorkItem[], templateOf: (item: WorkItem) => Template | undefined): MilestoneBoard {
  const first = items.length > 0 ? templateOf(items[0]) : undefined;
  const steps = orderedSteps(first);
  const stepIds = new Set(steps.map((s) => s.id));
  const exact = !!first && items.every((i) => templateOf(i)?.id === first.id && stepIds.has(i.current_step_id));
  const lanes: Lane[] = exact ? steps : LIFECYCLE_LANES;
  const byLane = new Map<string, WorkItem[]>(lanes.map((l) => [l.id, []]));
  for (const i of items) byLane.get(exact ? i.current_step_id : lifecycleStage(templateOf(i), i.current_step_id))!.push(i);
  return { lifecycle: !exact, lanes, items: byLane };
}

/** Where an item comes from: its workflow (instance) and that one's project. */
export interface ItemOrigin {
  workflowId: string;
  workflow: string;
  /** Empty when the workflow has no project. */
  projectId: string;
  project: string;
}

export const NO_PROJECT = 'No project';

export function itemOrigin(item: WorkItem, instances: Map<string, Instance>, projectName: (id: string) => string): ItemOrigin {
  const inst = instances.get(item.instance_id);
  const projectId = inst?.project_id ?? '';
  return {
    workflowId: item.instance_id,
    workflow: inst?.name || item.instance_id,
    projectId,
    project: projectId ? projectName(projectId) : NO_PROJECT,
  };
}

/** Pill text: the workflow, led by its project when the milestone spans several. */
export function originLabel(o: ItemOrigin, multiProject: boolean): string {
  return multiProject ? `${o.project} · ${o.workflow}` : o.workflow;
}

export function spansProjects(items: WorkItem[], originOf: (item: WorkItem) => ItemOrigin): boolean {
  return new Set(items.map((i) => originOf(i).projectId)).size > 1;
}

export interface ItemGroup {
  id: string;
  title: string;
  /** Project of a workflow group. */
  project?: string;
  items: WorkItem[];
}

/** Groups items by workflow or project, by name (items without a project last), keeping their order. */
export function groupItems(items: WorkItem[], by: 'workflow' | 'project', originOf: (item: WorkItem) => ItemOrigin): ItemGroup[] {
  const groups = new Map<string, ItemGroup>();
  for (const item of items) {
    const o = originOf(item);
    const id = by === 'workflow' ? o.workflowId : o.projectId;
    let g = groups.get(id);
    if (!g) {
      g = by === 'workflow' ? { id, title: o.workflow, project: o.project, items: [] } : { id, title: o.project, items: [] };
      groups.set(id, g);
    }
    g.items.push(item);
  }
  return [...groups.values()].sort(
    (a, b) => Number(!a.id) - Number(!b.id) || a.title.localeCompare(b.title) || a.id.localeCompare(b.id)
  );
}
