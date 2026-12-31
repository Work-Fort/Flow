// SPDX-License-Identifier: Apache-2.0
// Workflow boards with their progress (GET /v1/boards).
import { flowAPI } from '../client';

/** How items at a step count; `excluded` is an end step such as Declined. */
export type StepPhase = 'open' | 'in_progress' | 'done' | 'excluded';

export interface BoardStep {
  id: string;
  key: string;
  name: string;
  type: string;
  phase: StepPhase;
  count: number;
}

/** An unfinished item with at least one open blocker. */
export interface BlockedItem {
  id: string;
  title: string;
  step_id: string;
  /** The open blockers the caller may read, on any board. */
  blockers: { id: string; title: string; instance_id: string }[];
  /** Something the caller may not read blocks it (too). */
  hidden_blocker: boolean;
}

/** An item in progress; without `assigned_agent_id` nobody holds it. */
export interface ActiveItem {
  id: string;
  title: string;
  step_id: string;
  assigned_agent_id?: string;
}

export interface Board {
  instance_id: string;
  instance_key: string;
  name: string;
  status: string;
  project_id?: string;
  project_name?: string;
  /** Done and total leave out the excluded items. */
  done: number;
  total: number;
  in_progress: number;
  excluded: number;
  steps: BoardStep[];
  updated_at: string;
  /** Only when one board is requested. */
  overview?: { blocked: BlockedItem[]; active: ActiveItem[] };
}

export const boardsAPI = {
  /** All active boards the caller may read, sorted by project and name. */
  list: async () => (await flowAPI.get<Board[] | null>('/v1/boards')) ?? [],
  /** One board, whatever its status; undefined when it is not readable. */
  get: async (instanceId: string): Promise<Board | undefined> =>
    ((await flowAPI.get<Board[] | null>(`/v1/boards?instance_id=${encodeURIComponent(instanceId)}`)) ?? [])[0],
};

/** "Blocked by Move DB, Buy disks and an item you can't see". */
export function blockedBy(item: BlockedItem): string {
  const names = item.blockers.map((b) => b.title || b.id).join(', ');
  const hidden = item.hidden_blocker ? "an item you can't see" : '';
  return `Blocked by ${[names, hidden].filter(Boolean).join(' and ')}`;
}
