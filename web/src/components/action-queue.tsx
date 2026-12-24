// SPDX-License-Identifier: Apache-2.0
// Cross-project issue queue: the Action Queue (`/flow/inbox`, items waiting
// for the caller) and All Issues (`/flow/work-items`), filtered by facets
// that live in the URL, with a slide-over drawer to act on an item.
import { createMemo, createSignal, For, onCleanup, Show } from 'solid-js';
import { ActionDrawer } from './action-drawer';
import { AssigneeFilter, usePrincipals } from './assignee-picker';
import { flowAPI } from '../client';
import type { QueueFilters } from '../lib/deeplink';
import { formatDateTime, formatShortDateTime } from '../lib/datetime';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { priorityColor } from '../lib/item-columns';
import { parseTags } from '../lib/tags';
import {
  ACTION_KINDS,
  actionBadge,
  buildSearchQuery,
  clearFacets,
  filterChips,
  pageOffset,
  PRIORITIES,
  QUEUE_PAGE_SIZE,
  setFacet,
  SORTS,
  STATES,
  toneColor,
  type QueueMode,
} from '../lib/queue-filters';
import { createResource } from '../lib/resource';
import type { Instance } from '../stores/instances';
import { assigneeLabel } from '../stores/principals';
import type { Project } from '../stores/projects';
import { searchAPI, timestampISO, type ActionSummary, type SearchEntry } from '../stores/search';
import type { Template } from '../stores/templates';
import { workItemsAPI, type WorkItem } from '../stores/work-items';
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

/** One single-choice facet of the filter bar. */
function FacetSelect(props: FacetSelectProps) {
  return (
    <void-select size="sm" aria-label={props.label}>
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
  );
}

const asOptions = <T extends { id: string; name: string }>(list: readonly T[] | undefined) => (list ?? []).map((x) => ({ value: x.id, label: x.name }));
const plain = (list: readonly string[]) => list.map((v) => ({ value: v, label: v }));

function isPlainClick(e: MouseEvent) {
  return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;
}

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
    <>
      <void-page-head>
        <h1>{props.mode === 'needs' ? 'Action Queue' : 'All Issues'}</h1>
        <void-actions>
          <void-segmented-control
            size="sm"
            aria-label="Queue mode"
            value={props.mode}
            data-queue-mode=""
            ref={listen('void-change', (e: Event) => {
              const v = eventValue(e);
              if ((v === 'needs' || v === 'all') && v !== props.mode) props.onNavigate({ mode: v, drawerItemId: null }, 'push');
            })}
          >
            <void-segmented-control-item value="needs" data-mode="needs">
              {/* One grid cell: the item lays its children out as a grid. */}
              <span>
                Needs My Action{' '}
                <void-badge size="sm" color={props.summary?.total_count ? 'notice' : 'default'} role="status" data-count="needs">
                  {props.summary?.total_count ?? 0}
                </void-badge>
              </span>
            </void-segmented-control-item>
            <void-segmented-control-item value="all" data-mode="all">
              All Issues
            </void-segmented-control-item>
          </void-segmented-control>
          <void-button variant="outline" size="sm" data-action="open-board" onClick={() => props.onOpenBoard()}>
            Board
          </void-button>
          <void-button variant="ghost" size="sm" data-action="refresh" onClick={refresh}>
            Refresh
          </void-button>
        </void-actions>
      </void-page-head>

      <void-toolbar label="Issue filters">
        <void-input
          type="search"
          size="sm"
          aria-label="Search issues"
          placeholder="Search ID, title or description"
          data-filter="q"
          value={props.filters.q ?? ''}
          ref={(el: Element) => {
            onSearchTyped(el);
            onSearchCommitted(el);
          }}
        ></void-input>
        <AssigneeFilter value={props.filters.assignee ?? ''} directory={directory()} onChange={(v) => setFilter('assignee', v)} />
        <FacetSelect facet="project_id" label="Project filter" allLabel="All projects" value={props.filters.project_id} options={asOptions(projects())} onChange={(v) => setFilter('project_id', v)} />
        <FacetSelect facet="instance_id" label="Workflow filter" allLabel="All workflows" value={props.filters.instance_id} options={asOptions(visibleInstances())} onChange={(v) => setFilter('instance_id', v)} />
        <FacetSelect facet="template_id" label="Template filter" allLabel="All templates" value={props.filters.template_id} options={asOptions(templates())} onChange={(v) => setFilter('template_id', v)} />
        <FacetSelect facet="priority" label="Priority filter" allLabel="Any priority" value={props.filters.priority} options={plain(PRIORITIES)} onChange={(v) => setFilter('priority', v)} />
        <void-input
          size="sm"
          aria-label="Tag filter"
          placeholder="Tags, all of"
          data-filter="tag"
          value={props.filters.tag ?? ''}
          ref={listen('void-change', (e: Event) => setFilter('tag', parseTags(eventValue(e)).join(',')))}
        ></void-input>
        <FacetSelect facet="state" label="State filter" allLabel={props.mode === 'needs' ? 'Open (default)' : 'Any state'} value={props.filters.state} options={plain(STATES)} onChange={(v) => setFilter('state', v)} />
        <Show when={props.mode === 'needs'}>
          <FacetSelect facet="action_kind" label="Action type filter" allLabel="Any action" value={props.filters.action_kind} options={ACTION_KINDS} onChange={(v) => setFilter('action_kind', v)} />
        </Show>
        <FacetSelect facet="sort" label="Sort order" allLabel={SORTS[0].label} value={props.filters.sort} options={SORTS.slice(1)} onChange={(v) => setFilter('sort', v)} />
      </void-toolbar>

      <Show when={chips().length > 0}>
        <void-actions role="list" aria-label="Active filters" data-chips="">
          <For each={chips()}>
            {(chip) => (
              <void-tag
                removable
                size="sm"
                color="info"
                data-chip={chip.key}
                ref={listen('void-remove', (e: Event) => {
                  // Solid owns the chip list: keep the tag and drop the facet instead.
                  e.preventDefault();
                  setFilter(chip.key, undefined, 'push');
                })}
              >
                {chip.label}
              </void-tag>
            )}
          </For>
          <void-button variant="ghost" size="sm" data-action="clear-filters" onClick={() => props.onNavigate({ filters: clearFacets() }, 'push')}>
            Clear all
          </void-button>
        </void-actions>
      </Show>

      <Show when={quickError()}>
        <void-banner color="error">
          <void-banner-description>{quickError()}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={results.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load issues: {errorText(results.error)}</void-banner-description>
          <void-banner-actions>
            <void-button size="sm" variant="ghost" onClick={refresh}>Retry</void-button>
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
                when={chips().length === 0 && props.mode === 'needs'}
                fallback={
                  <>
                    <h3>No matching issues</h3>
                    <p>Try removing a filter.</p>
                  </>
                }
              >
                <h3>Nothing needs your action</h3>
                <p>Items assigned to you or waiting for your approval show up here.</p>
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
                          <a
                            href={props.itemHref(entry.id, entry.projectId)}
                            data-action="open-item"
                            onClick={(e: MouseEvent) => {
                              if (!isPlainClick(e)) return;
                              e.preventDefault();
                              openDrawer(entry);
                            }}
                          >
                            {entry.title || entry.id}
                          </a>{' '}
                          <void-badge size="sm" variant="outline" data-id-pill="">{entry.id}</void-badge>
                          <Show when={entry.tags.length}>
                            <void-actions><TagList tags={entry.tags} /></void-actions>
                          </Show>
                        </td>
                        <td>
                          <void-row-text>
                            <span>{entry.projectName || entry.projectId || '—'}</span>
                            <span data-void-type="caption">{entry.instanceName}</span>
                          </void-row-text>
                        </td>
                        <td>
                          <void-badge size="sm" variant="outline" color={toneColor(entry.tone)}>
                            {entry.status || entry.currentStepId}
                          </void-badge>
                          <Show when={badge()}>
                            {' '}
                            <void-badge size="sm" color={badge()!.color} data-action-kind={entry.actionKind}>{badge()!.label}</void-badge>
                          </Show>
                        </td>
                        <td data-assignee="">{assigneeLabel(directory()?.principals, entry.assignedAgentId)}</td>
                        <td>
                          <void-badge size="sm" variant="outline" color={priorityColor(entry.priority)}>{entry.priority}</void-badge>
                        </td>
                        <td title={entry.dueAt ? formatDateTime(entry.dueAt) : undefined}>
                          {entry.dueAt ? formatShortDateTime(entry.dueAt) : '—'}
                        </td>
                        <td title={formatDateTime(timestampISO(entry.updatedAt))}>{formatShortDateTime(timestampISO(entry.updatedAt))}</td>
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
                            <void-button size="sm" variant="ghost" data-action="open-drawer" onClick={() => openDrawer(entry)}>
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
              {offset() + 1}–{Math.min(offset() + items().length, total())} of {total()}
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
    </>
  );
}
