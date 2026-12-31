// SPDX-License-Identifier: Apache-2.0
// Cross-project issue queue: the Action Queue (`/flow/inbox`, items waiting
// for the caller) and All Issues (`/flow/work-items`), filtered by facets
// that live in the URL, with a slide-over drawer to act on an item.
import { createMemo, createSignal, For, onCleanup, Show } from 'solid-js';
import { ActionDrawer } from './action-drawer';
import { AssigneeFilter, usePrincipals } from './assignee-picker';
import { flowAPI } from '../client';
import type { QueueFilters } from '../lib/deeplink';
import { formatDateTime, formatShortDate, formatShortDateTime } from '../lib/datetime';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { parseTags } from '../lib/tags';
import {
  ACTION_KINDS,
  actionBadge,
  applyQuickFilter,
  buildSearchQuery,
  clearFacets,
  filterChips,
  pageOffset,
  PRIORITIES,
  QUEUE_PAGE_SIZE,
  QUICK_FILTERS,
  quickFilter,
  setFacet,
  SORTS,
  STATES,
  type QueueMode,
  type QuickFilter,
} from '../lib/queue-filters';
import { createResource } from '../lib/resource';
import { toneColor } from '../lib/step-tone';
import { VISUALLY_HIDDEN } from '../lib/visually-hidden';
import type { Instance } from '../stores/instances';
import { assigneeLabel } from '../stores/principals';
import type { Project } from '../stores/projects';
import { searchAPI, timestampISO, type ActionSummary, type SearchEntry } from '../stores/search';
import type { Template } from '../stores/templates';
import { workItemsAPI, type WorkItem } from '../stores/work-items';
import { FilterChips, FilterPopover } from './primitives/filter-popover';
import { ItemID } from './primitives/item-id';
import { ItemLink } from './primitives/item-link';
import { PriorityLabel } from './priority-label';
import { TagList } from './tag-list';

/** The built-in human-action template and its one-click completion. */
export const HUMAN_ACTION = { template: 'tpl_builtin_human_action', open: 'stp_ha_open', complete: 'trn_ha_complete' } as const;

export interface QueueNavigation {
  mode?: QueueMode;
  filters?: QueueFilters;
  /** `null` closes the drawer. */
  drawerItemId?: string | null;
}

interface Props {
  mode: QueueMode;
  filters: QueueFilters;
  drawerItemId: string | null;
  summary: ActionSummary | undefined;
  /** Applies a queue change; `push` adds a history entry, `replace` does not. */
  onNavigate: (change: QueueNavigation, history: 'push' | 'replace') => void;
  /** Re-reads the caller's action counts (after acting on an item). */
  onSummaryChanged: () => void;
  /** URL of an item's full detail page. */
  itemHref: (id: string, projectId?: string) => string;
  onOpenDetail: (id: string, entry?: SearchEntry) => void;
  /** Opens the per-instance board (for the project / workflow facets). */
  onOpenBoard: () => void;
}

const SEARCH_DEBOUNCE_MS = 300;

async function listOrEmpty<T>(path: string): Promise<T[]> {
  try {
    const list = await flowAPI.get<T[]>(path);
    return Array.isArray(list) ? list : [];
  } catch {
    return [];
  }
}

const nameMap = <T extends { id: string; name: string }>(list: T[] | undefined) => new Map((list ?? []).map((x) => [x.id, x.name]));

interface FacetSelectProps {
  facet: keyof QueueFilters;
  label: string;
  allLabel: string;
  value: string | undefined;
  options: readonly { value: string; label: string }[];
  onChange: (value: string) => void;
}

/** One single-choice facet of the filter popover. */
function FacetSelect(props: FacetSelectProps) {
  return (
    <void-field label={props.label}>
      <void-select size="sm">
        <select
          name={props.facet}
          data-filter={props.facet}
          value={props.value ?? ''}
          onChange={(e: Event) => props.onChange((e.target as HTMLSelectElement).value)}
        >
          <option value="" selected={!props.value}>{props.allLabel}</option>
          <Show when={props.value && !props.options.some((o) => o.value === props.value)}>
            <option value={props.value} selected>{props.value}</option>
          </Show>
          <For each={props.options}>{(o) => <option value={o.value} selected={o.value === props.value}>{o.label}</option>}</For>
        </select>
      </void-select>
    </void-field>
  );
}

const asOptions = <T extends { id: string; name: string }>(list: readonly T[] | undefined) => (list ?? []).map((x) => ({ value: x.id, label: x.name }));
const plain = (list: readonly string[]) => list.map((v) => ({ value: v, label: v }));

export function ActionQueue(props: Props) {
  const directory = usePrincipals();
  const [projects] = createResource(() => listOrEmpty<Project>('/v1/projects'));
  const [instances] = createResource(() => listOrEmpty<Instance>('/v1/instances'));
  const [templates] = createResource(() => listOrEmpty<Template>('/v1/templates'));

  const [version, setVersion] = createSignal(0);
  const query = createMemo(() => buildSearchQuery(props.mode, props.filters));
  const [results] = createResource(
    () => ({ q: query(), v: version() }),
    (src) => searchAPI.search(src.q)
  );
  const refresh = () => {
    setVersion((v) => v + 1);
    props.onSummaryChanged();
  };

  const names = createMemo(() => ({
    principals: directory()?.principals,
    projects: nameMap(projects()),
    instances: nameMap(instances()),
    templates: nameMap(templates()),
  }));
  const chips = createMemo(() => filterChips(props.mode, props.filters, names()));
  const quick = () => quickFilter(props.mode, props.filters);
  // The search box and the quick filter are in the toolbar itself.
  const secondary = () => chips().filter((c) => c.key !== 'q').length;
  const needsLabel = (label: string) => (props.summary?.total_count ? `${label} (${props.summary.total_count})` : label);
  function pickQuick(value: string) {
    if (!QUICK_FILTERS.some((o) => o.value === value) || value === quick()) return;
    const next = applyQuickFilter(value as QuickFilter, props.filters);
    props.onNavigate({ ...next, drawerItemId: null }, 'push');
  }
  /** Drops every filter but the quick one. */
  const clearAll = () => props.onNavigate({ filters: quick() === 'mine' ? { assignee: 'me' } : clearFacets() }, 'push');
  const visibleInstances = createMemo(() => {
    const p = props.filters.project_id;
    return (instances() ?? []).filter((i) => !p || i.project_id === p);
  });

  const items = () => results()?.items ?? [];
  const total = () => results()?.total ?? 0;
  const offset = () => pageOffset(props.filters);
  const pages = () => Math.max(1, Math.ceil(total() / QUEUE_PAGE_SIZE));
  const page = () => Math.floor(offset() / QUEUE_PAGE_SIZE) + 1;

  // The drawer's row, kept while the item drops out of the list after acting.
  const [drawerEntry, setDrawerEntry] = createSignal<SearchEntry | null>(null);
  const shownEntry = () => items().find((i) => i.id === props.drawerItemId) ?? (drawerEntry()?.id === props.drawerItemId ? drawerEntry() : null);

  function setFilter(key: keyof QueueFilters, value: string | undefined, history: 'push' | 'replace' = 'replace') {
    props.onNavigate({ filters: setFacet(props.filters, key, value) }, history);
  }

  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(searchTimer));
  function onSearchInput(value: string, now: boolean) {
    clearTimeout(searchTimer);
    if ((props.filters.q ?? '') === value.trim()) return;
    if (now) setFilter('q', value);
    else searchTimer = setTimeout(() => setFilter('q', value), SEARCH_DEBOUNCE_MS);
  }

  const onSearchTyped = listen('void-input', (e: Event) => onSearchInput(eventValue(e), false));
  const onSearchCommitted = listen('void-change', (e: Event) => onSearchInput(eventValue(e), true));

  function openDrawer(entry: SearchEntry) {
    setDrawerEntry(entry);
    props.onNavigate({ drawerItemId: entry.id }, 'push');
  }

  const [quickBusy, setQuickBusy] = createSignal<string | null>(null);
  const [quickError, setQuickError] = createSignal('');
  async function quickComplete(entry: SearchEntry) {
    setQuickBusy(entry.id);
    setQuickError('');
    try {
      await workItemsAPI.transition(entry.id, HUMAN_ACTION.complete);
      refresh();
    } catch (err) {
      setQuickError(`${entry.id}: ${errorText(err)}`);
    } finally {
      setQuickBusy(null);
    }
  }
  const canQuickComplete = (e: SearchEntry) =>
    (e.templateId === HUMAN_ACTION.template || e.templateKey === 'human-action') && e.currentStepId === HUMAN_ACTION.open;

  return (
    <void-stack gap="stack">
      <void-page-head>
        <h1>{props.mode === 'needs' ? 'Action Queue' : 'All Issues'}</h1>
        <void-actions>
          <void-button variant="outline" size="sm" data-action="open-board" onClick={() => props.onOpenBoard()}>
            Board
          </void-button>
          <void-button variant="outline" size="sm" data-action="refresh" onClick={refresh}>
            Refresh
          </void-button>
        </void-actions>
      </void-page-head>

      <void-toolbar label="Issue filters" style={{ 'flex-wrap': 'nowrap' }}>
        <void-input
          type="search"
          size="sm"
          aria-label="Search work items..."
          placeholder="Search work items..."
          data-filter="q"
          style={{ flex: '1 1 10.5rem', 'min-inline-size': '0', 'max-inline-size': '28rem' }}
          value={props.filters.q ?? ''}
          ref={(el: Element) => {
            onSearchTyped(el);
            onSearchCommitted(el);
          }}
        ></void-input>
        <void-select size="sm" aria-label="Queue" style={{ flex: '0 50 11rem', 'min-inline-size': '6rem' }}>
          <select data-queue-mode="" value={quick() ?? ''} onChange={(e: Event) => pickQuick((e.target as HTMLSelectElement).value)}>
            <Show when={!quick()}>
              <option value="" selected>{props.filters.state === 'all' ? 'Any state' : `State: ${props.filters.state}`}</option>
            </Show>
            <For each={QUICK_FILTERS}>
              {(o) => (
                <option value={o.value} selected={o.value === quick()}>
                  {o.value === 'needs' ? needsLabel(o.label) : o.label}
                </option>
              )}
            </For>
          </select>
        </void-select>
        <FilterPopover active={secondary()} onClear={clearAll}>
          <FacetSelect facet="project_id" label="Project" allLabel="All projects" value={props.filters.project_id} options={asOptions(projects())} onChange={(v) => setFilter('project_id', v)} />
          <FacetSelect facet="instance_id" label="Workflow" allLabel="All workflows" value={props.filters.instance_id} options={asOptions(visibleInstances())} onChange={(v) => setFilter('instance_id', v)} />
          <FacetSelect facet="template_id" label="Template" allLabel="All templates" value={props.filters.template_id} options={asOptions(templates())} onChange={(v) => setFilter('template_id', v)} />
          <AssigneeFilter value={props.filters.assignee ?? ''} directory={directory()} onChange={(v) => setFilter('assignee', v)} />
          <FacetSelect facet="priority" label="Priority" allLabel="Any priority" value={props.filters.priority} options={plain(PRIORITIES)} onChange={(v) => setFilter('priority', v)} />
          <void-field label="Tags">
            <void-input
              size="sm"
              placeholder="Tags, all of"
              data-filter="tag"
              value={props.filters.tag ?? ''}
              ref={listen('void-change', (e: Event) => setFilter('tag', parseTags(eventValue(e)).join(',')))}
            ></void-input>
          </void-field>
          <FacetSelect facet="state" label="State" allLabel="Open (default)" value={props.filters.state} options={plain(STATES)} onChange={(v) => setFilter('state', v)} />
          <Show when={props.mode === 'needs'}>
            <FacetSelect facet="action_kind" label="Action" allLabel="Any action" value={props.filters.action_kind} options={ACTION_KINDS} onChange={(v) => setFilter('action_kind', v)} />
          </Show>
          <FacetSelect facet="sort" label="Sort" allLabel={SORTS[0].label} value={props.filters.sort} options={SORTS.slice(1)} onChange={(v) => setFilter('sort', v)} />
        </FilterPopover>
      </void-toolbar>

      <FilterChips chips={chips()} onRemove={(key) => setFilter(key, undefined, 'push')} onClear={clearAll} />

      <Show when={quickError()}>
        <void-banner color="error">
          <void-banner-description>{quickError()}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={results.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load issues: {errorText(results.error)}</void-banner-description>
          <void-banner-actions>
            <void-button size="sm" variant="outline" onClick={refresh}>Retry</void-button>
          </void-banner-actions>
        </void-banner>
      </Show>
      <Show when={results.loading && !results()}>
        <void-skeleton shape="text" data-loading="" />
      </Show>

      <Show when={results()}>
        <Show
          when={items().length > 0}
          fallback={
            <void-empty bordered size="sm" data-empty="">
              <Show
                when={chips().length === 0}
                fallback={
                  <>
                    <h3>No work items match the current filters.</h3>
                    <void-actions justify="center">
                      <void-button size="sm" variant="outline" data-action="clear-empty" onClick={clearAll}>Clear filters</void-button>
                    </void-actions>
                  </>
                }
              >
                <Show when={props.mode === 'needs'} fallback={<h3>No work items yet.</h3>}>
                  <h3>Nothing needs your action</h3>
                  <p>Items assigned to you or waiting for your approval show up here.</p>
                </Show>
              </Show>
            </void-empty>
          }
        >
          <void-table compact hoverable sticky-header manual stack="48rem" aria-label={props.mode === 'needs' ? 'Action queue' : 'All issues'}>
            <table>
              <thead>
                <tr>
                  <th data-stack="title">Item</th>
                  <th>Project / Workflow</th>
                  <th>Step</th>
                  <th>Assignee</th>
                  <th>Priority</th>
                  <th>Due</th>
                  <th>Updated</th>
                  <th data-stack="actions">Actions</th>
                </tr>
              </thead>
              <tbody>
                <For each={items()}>
                  {(entry) => {
                    const badge = () => actionBadge(entry.actionKind);
                    return (
                      <tr
                        data-item={entry.id}
                        aria-selected={entry.id === props.drawerItemId ? 'true' : undefined}
                        onClick={(e: MouseEvent) => {
                          if ((e.target as Element).closest('a, button, void-button, select, input')) return;
                          openDrawer(entry);
                        }}
                      >
                        <td>
                          <void-row-text>
                            <strong>
                              <ItemLink href={props.itemHref(entry.id, entry.projectId)} onOpen={() => openDrawer(entry)}>
                                {entry.title || entry.id}
                              </ItemLink>
                            </strong>
                          </void-row-text>
                          <void-actions>
                            <span data-void-type="caption" data-id-pill=""><ItemID id={entry.id} /></span>
                            <TagList tags={entry.tags} />
                          </void-actions>
                        </td>
                        <td>
                          <void-row-text>
                            <span>{entry.projectName || entry.projectId}</span>
                            <span data-void-type="caption">{entry.instanceName}</span>
                          </void-row-text>
                        </td>
                        <td>
                          <void-state color={toneColor(entry.tone)} data-step={entry.currentStepId}>
                            {entry.status || entry.currentStepId}
                          </void-state>
                          <Show when={badge()}>
                            {' '}
                            <void-badge size="sm" color={badge()!.color} data-action-kind={entry.actionKind}>{badge()!.label}</void-badge>
                          </Show>
                        </td>
                        <td data-assignee="">{assigneeLabel(directory()?.principals, entry.assignedAgentId)}</td>
                        <td>
                          <PriorityLabel priority={entry.priority} />
                        </td>
                        <td style={{ 'white-space': 'nowrap' }} data-due="">
                          <Show when={entry.dueAt} fallback={<span style={VISUALLY_HIDDEN}>No due date</span>}>
                            <void-tooltip>
                              <void-tooltip-trigger>
                                <time datetime={entry.dueAt} tabindex={0}>{formatShortDate(entry.dueAt)}</time>
                              </void-tooltip-trigger>
                              <void-tooltip-content>{formatDateTime(entry.dueAt)}</void-tooltip-content>
                            </void-tooltip>
                          </Show>
                        </td>
                        <td style={{ 'white-space': 'nowrap' }} title={formatDateTime(timestampISO(entry.updatedAt))}>{formatShortDateTime(timestampISO(entry.updatedAt))}</td>
                        <td>
                          <void-actions>
                            <Show when={canQuickComplete(entry)}>
                              <void-button
                                size="sm"
                                variant="outline"
                                color="success"
                                data-action="quick-complete"
                                disabled={quickBusy() === entry.id}
                                onClick={() => void quickComplete(entry)}
                              >
                                Complete
                              </void-button>
                            </Show>
                            <void-button size="sm" variant="outline" data-action="open-drawer" onClick={() => openDrawer(entry)}>
                              {entry.actionKind === 'approval' || entry.actionKind === 'both' ? 'Review' : 'Open'}
                            </void-button>
                          </void-actions>
                        </td>
                      </tr>
                    );
                  }}
                </For>
              </tbody>
            </table>
          </void-table>
        </Show>
        <Show when={total() > 0}>
          <void-actions>
            <span data-void-type="caption" data-total="">
              {offset() + 1} to {Math.min(offset() + items().length, total())} of {total()}
            </span>
            <Show when={pages() > 1}>
              <void-pagination
                size="sm"
                landmark="none"
                total={pages()}
                value={page()}
                ref={listen('void-change', (e: Event) => {
                  e.preventDefault();
                  const p = Number((e as CustomEvent<{ value: number }>).detail?.value);
                  if (Number.isFinite(p) && p >= 1) setFilter('offset', p > 1 ? String((p - 1) * QUEUE_PAGE_SIZE) : '', 'push');
                })}
              ></void-pagination>
            </Show>
          </void-actions>
        </Show>
      </Show>

      <ActionDrawer
        itemId={props.drawerItemId}
        entry={shownEntry()}
        directory={directory()}
        detailHref={(id) => props.itemHref(id, shownEntry()?.projectId)}
        onOpenDetail={(id) => props.onOpenDetail(id, shownEntry() ?? undefined)}
        onClose={() => props.onNavigate({ drawerItemId: null }, 'push')}
        onChanged={(_item: WorkItem) => refresh()}
      />
    </void-stack>
  );
}
