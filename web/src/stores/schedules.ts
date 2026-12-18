// SPDX-License-Identifier: Apache-2.0
import { flowAPI, FlowAPIError } from '../client';

/** A Flow schedule (GET /v1/schedules). Exactly one of cron_expr, interval and run_at is set. */
export interface Schedule {
  id: string;
  name: string;
  agent_id: string;
  project_id?: string;
  instance_id?: string;
  cron_expr?: string;
  interval?: string;
  run_at?: string;
  prompt?: string;
  target?: string;
  enabled: boolean;
  next_run_at?: string;
  last_fired_at?: string;
  labels?: Record<string, string>;
  work_item_id?: string;
  only_in_step_id?: string;
  created_by?: string;
  created_at: string;
  updated_at: string;
}

export type ScheduleStatus = 'armed' | 'fired' | 'disabled';

/** Label value Flow puts on wakes it manages for a step's `timed_wake`. */
export const TIMED_WAKE_LABEL = 'flow.managed';

export function isTimedWake(s: Schedule): boolean {
  return s.labels?.[TIMED_WAKE_LABEL] === 'timed_wake';
}

/** A fired one-shot has no next run left; otherwise disabled beats armed. */
export function scheduleStatus(s: Schedule): ScheduleStatus {
  if (s.run_at && s.last_fired_at && !s.next_run_at) return 'fired';
  if (!s.enabled) return 'disabled';
  return 'armed';
}

export interface WorkItemSchedules {
  schedules: Schedule[];
  /** The caller may not list this item's schedules (403). */
  forbidden: boolean;
}

const enc = encodeURIComponent;

export const schedulesAPI = {
  listForWorkItem: async (workItemId: string): Promise<WorkItemSchedules> => {
    try {
      const res = await flowAPI.get<{ schedules: Schedule[] | null }>(`/v1/schedules?work_item_id=${enc(workItemId)}`);
      return { schedules: res?.schedules ?? [], forbidden: false };
    } catch (err) {
      if (err instanceof FlowAPIError && err.status === 403) return { schedules: [], forbidden: true };
      throw err;
    }
  },
  delete: (id: string) => flowAPI.delete<void>(`/v1/schedules/${enc(id)}`),
};
