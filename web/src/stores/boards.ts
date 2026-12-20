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
}

export const boardsAPI = {
  /** All active boards the caller may read, sorted by project and name. */
  list: async () => (await flowAPI.get<Board[] | null>('/v1/boards')) ?? [],
  /** One board, whatever its status; undefined when it is not readable. */
  get: async (instanceId: string): Promise<Board | undefined> =>
    ((await flowAPI.get<Board[] | null>(`/v1/boards?instance_id=${encodeURIComponent(instanceId)}`)) ?? [])[0],
};
