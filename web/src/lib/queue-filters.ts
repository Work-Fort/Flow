// SPDX-License-Identifier: Apache-2.0
// Filter state of the cross-project issue queue (Action Queue and All
// Issues): the facets, their chips, and the GET /v1/items query they make.
import { queueFilterEntries, type QueueFilters } from './deeplink';
import type { SearchQuery } from '../stores/search';
import { assigneeLabel, type Principal } from '../stores/principals';
import { PRIORITIES } from '../stores/work-items';

export type QueueMode = 'needs' | 'all';

export const QUEUE_PAGE_SIZE = 25;

export const STATES = ['open', 'closed', 'all'] as const;
export const ACTION_KINDS = [
  { value: 'assigned', label: 'Assigned to me' },
  { value: 'approval', label: 'Awaiting my approval' },
] as const;
export const SORTS = [
  { value: 'updated_desc', label: 'Recently updated' },
  { value: 'priority_desc', label: 'Priority' },
  { value: 'due_asc', label: 'Due soonest' },
  { value: 'created_desc', label: 'Newest' },
] as const;
export { PRIORITIES };

/** Facets that are chips (the search box and paging are not). */
export const CHIP_FACETS = ['assignee', 'project_id', 'instance_id', 'template_id', 'priority', 'tag', 'state', 'action_kind', 'sort'] as const;
export type ChipFacet = (typeof CHIP_FACETS)[number];

const FACET_LABELS: Record<ChipFacet | 'q', string> = {
  q: 'Search',
  assignee: 'Assignee',
  project_id: 'Project',
  instance_id: 'Workflow',
  template_id: 'Template',
  priority: 'Priority',
  tag: 'Tags',
  state: 'State',
  action_kind: 'Action',
  sort: 'Sort',
};

/** Names used to label chips; unknown IDs show as themselves. */
export interface FacetNames {
  principals?: readonly Principal[];
  projects?: ReadonlyMap<string, string>;
  instances?: ReadonlyMap<string, string>;
  templates?: ReadonlyMap<string, string>;
}

export interface FilterChip {
  key: ChipFacet | 'q';
  label: string;
}

/** Facets that only apply in one mode. */
function appliesIn(mode: QueueMode, key: keyof QueueFilters): boolean {
  return key !== 'action_kind' || mode === 'needs';
}

/** The filters of `f` that apply in `mode` (others are kept in the URL but ignored). */
export function effectiveFilters(mode: QueueMode, f: QueueFilters): QueueFilters {
  const out: QueueFilters = {};
  for (const [k, v] of queueFilterEntries(f)) if (appliesIn(mode, k)) out[k] = v;
  return out;
}

export function assigneeFilterLabel(value: string, principals?: readonly Principal[]): string {
  const v = value.toLowerCase();
  if (v === 'me') return 'Me';
  if (v === 'unassigned') return 'Unassigned';
  return assigneeLabel(principals, value);
}

function facetValueLabel(key: ChipFacet | 'q', value: string, names: FacetNames): string {
  switch (key) {
    case 'assignee':
      return assigneeFilterLabel(value, names.principals);
    case 'project_id':
      return names.projects?.get(value) ?? value;
    case 'instance_id':
      return names.instances?.get(value) ?? value;
    case 'template_id':
      return names.templates?.get(value) ?? value;
    case 'action_kind':
      return ACTION_KINDS.find((a) => a.value === value)?.label ?? value;
    case 'sort':
      return SORTS.find((s) => s.value === value)?.label ?? value;
    default:
      return value;
  }
}

/** One removable chip per active facet, in URL order (the search box included). */
export function filterChips(mode: QueueMode, f: QueueFilters, names: FacetNames = {}): FilterChip[] {
  const out: FilterChip[] = [];
  for (const [k, v] of queueFilterEntries(effectiveFilters(mode, f))) {
    if (k === 'offset') continue;
    out.push({ key: k, label: `${FACET_LABELS[k]}: ${facetValueLabel(k, v, names)}` });
  }
  return out;
}

/**
 * Sets (or clears, with an empty value) one facet. Any facet change resets
 * paging to the first page.
 */
export function setFacet(f: QueueFilters, key: keyof QueueFilters, value: string | undefined): QueueFilters {
  const next: QueueFilters = { ...f };
  const v = value?.trim();
  if (v) next[key] = v;
  else delete next[key];
  if (key !== 'offset') delete next.offset;
  return next;
}

/** Clears every facet (the mode is the screen, so it stays). */
export function clearFacets(): QueueFilters {
  return {};
}

export function pageOffset(f: QueueFilters): number {
  const n = Number.parseInt(f.offset ?? '', 10);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

/** The GET /v1/items query for a mode and its filters. */
export function buildSearchQuery(mode: QueueMode, f: QueueFilters, limit = QUEUE_PAGE_SIZE): SearchQuery {
  const eff = effectiveFilters(mode, f);
  const q: SearchQuery = {};
  for (const [k, v] of queueFilterEntries(eff)) {
    if (k !== 'offset') q[k] = v;
  }
  if (mode === 'needs') q.needs_my_action = true;
  q.limit = limit;
  const offset = pageOffset(eff);
  if (offset > 0) q.offset = offset;
  return q;
}

/** Label of an item's action-needed badge, or '' when it waits for nothing from the caller. */
export function actionBadge(kind: string | undefined): { label: string; color: 'info' | 'notice' } | null {
  switch (kind) {
    case 'assigned':
      return { label: 'Assigned', color: 'info' };
    case 'approval':
      return { label: 'Awaiting Approval', color: 'notice' };
    case 'both':
      return { label: 'Assigned · Awaiting Approval', color: 'notice' };
    default:
      return null;
  }
}

/** `<void-badge color>` of a step tone. */
export function toneColor(tone: string | undefined): 'default' | 'info' | 'success' | 'warning' | 'error' {
  switch (tone) {
    case 'info':
      return 'info';
    case 'success':
      return 'success';
    case 'warning':
      return 'warning';
    case 'danger':
      return 'error';
    default:
      return 'default';
  }
}
