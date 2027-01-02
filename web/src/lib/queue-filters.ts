// SPDX-License-Identifier: Apache-2.0
// Filter state of the cross-project issue queue (Action Queue and All
// Issues): the facets, their chips, and the GET /v1/items query they make.
import { queueFilterEntries, type QueueFilters } from './deeplink';
import { toDueWithin } from './badge-window';
import type { BadgeWindow } from '../stores/preferences';
import type { SearchQuery } from '../stores/search';
import { assigneeLabel, type Principal } from '../stores/principals';
import { BLOCKED_STEP } from './blocked-step';
import { priorityName } from './item-columns';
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
/** The order of a queue until another is picked. */
export const defaultSort = (mode: QueueMode) => (mode === 'needs' ? 'due_asc' : 'updated_desc');
export { PRIORITIES };

/** The quick filter: whose items the queue shows. */
export const QUICK_FILTERS = [
  { value: 'open', label: 'All open' },
  { value: 'mine', label: 'Assigned to me' },
] as const;
export type QuickFilter = (typeof QUICK_FILTERS)[number]['value'];

/** The quick filter that matches All Issues, or undefined when it shows closed items too. The Action Queue has none. */
export function quickFilter(mode: QueueMode, f: QueueFilters): QuickFilter | undefined {
  if (mode === 'needs' || (f.state && f.state !== 'open')) return undefined;
  return f.assignee === 'me' ? 'mine' : 'open';
}

/** The filters of a quick filter; the other facets stay. */
export function applyQuickFilter(q: QuickFilter, f: QueueFilters): QueueFilters {
  const filters = setFacet(f, 'state', undefined);
  if (q === 'mine') return setFacet(filters, 'assignee', 'me');
  return filters.assignee === 'me' ? setFacet(filters, 'assignee', undefined) : filters;
}

/** Facets that are chips (the search box and paging are not). */
export const CHIP_FACETS = ['assignee', 'project_id', 'instance_id', 'template_id', 'priority', 'tag', 'state', 'action_kind', 'sort'] as const;
/** Has its own buttons. */
const UNCHIPPED: readonly (keyof QueueFilters)[] = ['offset', 'due_within'];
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
  return (key !== 'action_kind' && key !== 'due_within') || mode === 'needs';
}

/** The filters of `f` that apply in `mode` (others are kept in the URL but ignored). */
export function effectiveFilters(mode: QueueMode, f: QueueFilters): QueueFilters {
  const out: QueueFilters = {};
  for (const [k, v] of queueFilterEntries(f)) if (appliesIn(mode, k) && !(k === 'sort' && v === defaultSort(mode))) out[k] = v;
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
    case 'priority':
      return priorityName(value);
    case 'sort':
      return SORTS.find((s) => s.value === value)?.label ?? value;
    default:
      return value;
  }
}

/** One removable chip per active facet the quick filter does not show, in URL order (the search box included). */
export function filterChips(mode: QueueMode, f: QueueFilters, names: FacetNames = {}): FilterChip[] {
  const out: FilterChip[] = [];
  const quick = quickFilter(mode, f);
  for (const [k, v] of queueFilterEntries(effectiveFilters(mode, f))) {
    if (UNCHIPPED.includes(k)) continue;
    // The quick filter already shows these.
    if ((k === 'assignee' && quick === 'mine') || (k === 'state' && v === 'open')) continue;
    const key = k as ChipFacet | 'q';
    out.push({ key, label: `${FACET_LABELS[key]}: ${facetValueLabel(key, v, names)}` });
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

/** Clears every facet but how far ahead the queue looks (the mode is the screen, so it stays). */
export function clearFacets(f: QueueFilters): QueueFilters {
  return f.due_within ? { due_within: f.due_within } : {};
}

export function pageOffset(f: QueueFilters): number {
  const n = Number.parseInt(f.offset ?? '', 10);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

/** The GET /v1/items query for a mode and its filters; `window` is how far ahead the Action Queue looks. */
export function buildSearchQuery(mode: QueueMode, f: QueueFilters, window: BadgeWindow = null, limit = QUEUE_PAGE_SIZE): SearchQuery {
  const eff = effectiveFilters(mode, f);
  const q: SearchQuery = {};
  for (const [k, v] of queueFilterEntries(eff)) {
    if (!UNCHIPPED.includes(k)) q[k] = v;
  }
  if (mode === 'needs') {
    q.needs_my_action = true;
    q.sort ??= defaultSort(mode);
    if (window !== null) q.due_within = toDueWithin(window);
  }
  // The server lists closed items too unless told otherwise.
  else q.state ??= 'open';
  q.limit = limit;
  const offset = pageOffset(eff);
  if (offset > 0) q.offset = offset;
  return q;
}

/** The most blocked items the Action Queue lists below itself. */
export const BLOCKED_LIMIT = 200;

/**
 * The query for the caller's blocked items under the queue's filters, or null
 * when those leave none. It returns also those that are back in the queue because they are
 * nearly due, which have an action kind.
 */
export function blockedQuery(f: QueueFilters): SearchQuery | null {
  const { assignee, state, action_kind, sort: _sort, offset: _offset, due_within: _due, ...rest } = f;
  if ((assignee && assignee !== 'me') || state === 'closed' || action_kind === 'approval') return null;
  return { ...buildSearchQuery('all', rest, null, BLOCKED_LIMIT), assignee: 'me', step_id: BLOCKED_STEP, sort: 'due_asc' };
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
