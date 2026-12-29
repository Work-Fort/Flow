// SPDX-License-Identifier: Apache-2.0
// Cross-project work item search (GET /v1/items) and the caller's action
// summary (GET /v1/me/action-summary).
import {
  SearchWorkItemsResponseSchema,
  fromWireJson,
  type SearchWorkItemsResponse,
  type WorkItemRow,
} from '@workfort/proto';
import { flowAPI } from '../client';

type JsonValue = Parameters<typeof fromWireJson>[1];

/** One row of GET /v1/items; text fields are '' when the item has none. */
export type SearchEntry = WorkItemRow;

/** Decodes the ProtoJSON body of GET /v1/items; `items` is [] when left out. */
export function decodeSearch(body: JsonValue): SearchWorkItemsResponse {
  return fromWireJson(SearchWorkItemsResponseSchema, body);
}

/** The RFC 3339 time of a Proto timestamp ('' when unset). */
export function timestampISO(ts: SearchEntry['updatedAt']): string {
  return ts ? new Date(Number(ts.seconds) * 1000 + ts.nanos / 1e6).toISOString() : '';
}

export interface ActionSummary {
  assigned_count: number;
  approval_count: number;
  total_count: number;
  /** The items of total_count within the caller's badge window; only while they set one. */
  due_soon_count?: number;
}

/** The number on the action badge. */
export const badgeCount = (s: ActionSummary | undefined): number => s?.due_soon_count ?? s?.total_count ?? 0;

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
  search: async (q: SearchQuery) => {
    const qs = searchQueryString(q);
    return decodeSearch(await flowAPI.get<JsonValue>(`/v1/items${qs ? `?${qs}` : ''}`));
  },
  actionSummary: () => flowAPI.get<ActionSummary>('/v1/me/action-summary'),
};
