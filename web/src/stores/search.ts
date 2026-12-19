// SPDX-License-Identifier: Apache-2.0
// Cross-project work item search (GET /v1/items) and the caller's action
// summary (GET /v1/me/action-summary).
import { flowAPI } from '../client';

export type ActionKind = '' | 'assigned' | 'approval' | 'both';
export type StepTone = 'neutral' | 'info' | 'success' | 'warning' | 'danger';

/** One row of GET /v1/items. */
export interface SearchEntry {
  id: string;
  title: string;
  instance_id: string;
  instance_name: string;
  project_id?: string;
  project_name?: string;
  template_id?: string;
  template_key?: string;
  current_step_id: string;
  /** Name of the current step. */
  status?: string;
  tone?: StepTone;
  step_type?: 'task' | 'gate';
  is_terminal: boolean;
  assigned_agent_id?: string;
  action_kind: ActionKind;
  priority: string;
  requester?: string;
  due_at?: string;
  action_urls_count?: number;
  url: string;
  created_at?: string;
  updated_at: string;
}

export interface SearchResult {
  items: SearchEntry[];
  total: number;
}

export interface ActionSummary {
  assigned_count: number;
  approval_count: number;
  total_count: number;
}

/** Query of GET /v1/items; unset or empty values are left out. */
export type SearchQuery = Record<string, string | number | boolean | undefined>;

export function searchQueryString(q: SearchQuery): string {
  const params = new URLSearchParams();
  for (const [k, v] of Object.entries(q)) {
    if (v === undefined || v === '' || v === false) continue;
    params.set(k, String(v));
  }
  return params.toString();
}

export const searchAPI = {
  search: (q: SearchQuery) => {
    const qs = searchQueryString(q);
    return flowAPI.get<SearchResult>(`/v1/items${qs ? `?${qs}` : ''}`);
  },
  actionSummary: () => flowAPI.get<ActionSummary>('/v1/me/action-summary'),
};
