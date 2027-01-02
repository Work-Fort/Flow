// SPDX-License-Identifier: Apache-2.0
// Cross-project issue queue: the Action Queue (`/flow/inbox`, items waiting
// for the caller) and All Issues (`/flow/work-items`), filtered by facets
// that live in the URL, with a quick view to act on an item. The Action Queue
// is grouped by due day and opens with the person's own due window; its buttons
// look further ahead without changing that setting.
import { createMemo, createSignal, For, onCleanup, Show } from 'solid-js';
import { QuickView } from './quick-view';
import { AssigneeFilter, usePrincipals } from './assignee-picker';
import { flowAPI } from '../client';
import type { QueueFilters } from '../lib/deeplink';
import { adoptStyles } from '../lib/adopt-styles';
import { createBlockReasons } from '../lib/blocked';
import { isBlockedStep } from '../lib/blocked-step';
import { fromDueWithin, horizons, toDueWithin } from '../lib/badge-window';
import { formatDateTime, formatShortDate, formatShortDateTime } from '../lib/datetime';
import { dueDay, dueText, dueTitle, groupByDue, readDue, type DueGroup } from '../lib/due-groups';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { priorityName } from '../lib/item-columns';
import { createMediaQuery } from '../lib/media-query';
import { parseTags } from '../lib/tags';
import {
  ACTION_KINDS,
  actionBadge,
  applyQuickFilter,
  blockedQuery,
  buildSearchQuery,
  clearFacets,
  defaultSort,
  effectiveFilters,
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
import { preferencesAPI, type BadgeWindow } from '../stores/preferences';
import type { Project } from '../stores/projects';
import { searchAPI, timestampISO, type SearchEntry, type SearchQuery } from '../stores/search';
import type { Template } from '../stores/templates';
import { workItemsAPI, type WorkItem } from '../stores/work-items';
import { AddDueDate } from './add-due-date';
import { BlockedNote } from './blocked-note';
import { FilterChips, FilterPopover } from './primitives/filter-popover';
import { ItemID } from './primitives/item-id';
import { ItemLink } from './primitives/item-link';
import { PriorityLabel } from './priority-label';
import { ALL_STACK, PHONE, QUEUE_CSS } from './queue-styles';
import { TagList } from './tag-list';

/** The built-in human-action template and its one-click completion. */
export const HUMAN_ACTION = { template: 'tpl_builtin_human_action', open: 'stp_ha_open', complete: 'trn_ha_complete' } as const;

export interface QueueNavigation {
  filters?: QueueFilters;
  /** `null` closes the quick view. */
  drawerItemId?: string | null;
}

interface Props {
  mode: QueueMode;
  filters: QueueFilters;
  drawerItemId: string | null;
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

/** A day of the Action Queue; without a label, a list in another order. */
type Section = DueGroup<SearchEntry>;

const SEARCH_DEBOUNCE_MS = 300;

/** A count that fits the three digits its button has room for. */
const countText = (n: number | undefined) => (n === undefined ? '' : n > 999 ? '1k+' : String(n));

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
  adoptStyles(QUEUE_CSS);
  const phone = createMediaQuery(PHONE);
  /** The buttons beside the title, Search and Filters are large enough for a finger. */
  const touch = () => props.mode === 'needs' && phone();
  const directory = usePrincipals();
  const [projects] = createResource(() => listOrEmpty<Project>('/v1/projects'));
  const [instances] = createResource(() => listOrEmpty<Instance>('/v1/instances'));
  const [templates] = createResource(() => listOrEmpty<Template>('/v1/templates'));

  const [version, setVersion] = createSignal(0);
  const [preference] = createResource(() => props.mode === 'needs', () => preferencesAPI.getBadgeWindow());
  /** The person's own default; everything shows when it can't be read. Undefined until loaded. */
  const savedWindow = (): BadgeWindow | undefined => {
    const own = preference();
    return own === undefined && preference.error ? null : own;
  };
  const shownWindow = (): BadgeWindow | undefined => {
    const picked = fromDueWithin(props.filters.due_within);
    return picked === undefined ? savedWindow() : picked;
  };
  const segments = createMemo(() => horizons(savedWindow(), shownWindow()));
  /** Shows another window. The saved default stays as it is. */
  function lookAhead(window: BadgeWindow | undefined) {
    if (window === undefined || window === shownWindow()) return;
    setFilter('due_within', window === savedWindow() ? undefined : toDueWithin(window), 'push');
  }

  const query = createMemo(() => {
    if (props.mode === 'all') return buildSearchQuery('all', props.filters);
    const window = shownWindow();
    return window === undefined ? null : buildSearchQuery('needs', props.filters, window);
  });
  const [results] = createResource(
    () => query() && { q: query()!, v: version() },
    (src) => searchAPI.search(src.q)
  );

  // How many items each window has under the same filters: the total of its
  // one-row search.
  const countKey = createMemo(() => JSON.stringify([setFacet(setFacet(props.filters, 'offset', undefined), 'due_within', undefined), segments().map((h) => h.window)]));
  const [counts] = createResource(
    () => props.mode === 'needs' && shownWindow() !== undefined && { key: countKey(), v: version() },
    async ({ key }) => {
      const [filters, windows] = JSON.parse(key) as [QueueFilters, BadgeWindow[]];
      try {
        return new Map(await Promise.all(windows.map(async (w) => [w, (await searchAPI.search(buildSearchQuery('needs', filters, w, 1))).total ?? 0] as const)));
      } catch {
        return undefined;
      }
    }
  );
  /** Items the window leaves out. */
  const later = () => {
    const window = shownWindow();
    if (props.mode !== 'needs' || window === undefined || window === null) return 0;
    return Math.max(0, (counts()?.get(null) ?? 0) - (counts()?.get(window) ?? 0));
  };
  const range = () => (props.mode === 'needs' ? segments().find((h) => h.window === shownWindow())?.range : undefined);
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
  function pickQuick(value: string) {
    if (!QUICK_FILTERS.some((o) => o.value === value) || value === quick()) return;
    props.onNavigate({ filters: applyQuickFilter(value as QuickFilter, props.filters), drawerItemId: null }, 'push');
  }
  /** Drops every filter but the quick one. */
  const clearAll = () => props.onNavigate({ filters: quick() === 'mine' ? { assignee: 'me' } : clearFacets(props.filters) }, 'push');
  const visibleInstances = createMemo(() => {
    const p = props.filters.project_id;
    return (instances() ?? []).filter((i) => !p || i.project_id === p);
  });

  const items = () => results()?.items ?? [];
  const total = () => results()?.total ?? 0;

  // Blocked items that wait for someone else are below the queue. Those nearly
  // due are in it: the server gives them an action kind.
  const [blockedOpen, setBlockedOpen] = createSignal(false);
  const [blocked] = createResource(
    () => {
      const q = props.mode === 'needs' && blockedQuery(props.filters);
      return q && JSON.stringify([q, version()]);
    },
    async (key) => {
      const found = await searchAPI.search((JSON.parse(key) as [SearchQuery])[0]).catch(() => undefined);
      const rows = found?.items.filter((e) => isBlockedStep(e.currentStepId)) ?? [];
      const waiting = rows.filter((e) => !e.actionKind);
      return { waiting, count: waiting.length > 0 ? (found?.total ?? 0) - (rows.length - waiting.length) : 0 };
    }
  );
  const reasonOf = createBlockReasons(
    () => [...items(), ...(blockedOpen() ? blocked()?.waiting ?? [] : [])].filter((e) => isBlockedStep(e.currentStepId)).map((e) => e.id),
    version
  );
  const note = (entry: SearchEntry) => (
    <Show when={isBlockedStep(entry.currentStepId)}><BlockedNote reason={reasonOf(entry.id)} /></Show>
  );
  const offset = () => pageOffset(props.filters);
  const pages = () => Math.max(1, Math.ceil(total() / QUEUE_PAGE_SIZE));
  const page = () => Math.floor(offset() / QUEUE_PAGE_SIZE) + 1;

  // Another order than by due date has no days to group by.
  const grouped = () => props.mode === 'needs' && !effectiveFilters('needs', props.filters).sort;
  const sections = createMemo((): Section[] => (grouped() ? groupByDue(items()) : [{ key: 'all', label: '', overdue: false, entries: items() }]));
  const dated = (e: SearchEntry) => (props.mode === 'needs' ? !!readDue(e.dueAt) : !!e.dueAt);
  const overdue = (e: SearchEntry) => props.mode === 'needs' && !!readDue(e.dueAt)?.overdue;
  const dueLabel = (e: SearchEntry) => (grouped() ? dueText(e.dueAt) : formatShortDate(e.dueAt));

  // Whether the caller may change the undated items: GET /v1/items/{id} says so,
  // and the answer is the same for a whole instance. Who may approve may write.
  const [writable] = createResource(
    () => props.mode === 'needs' && !phone() && items().filter((e) => !dated(e)),
    async (undated) => {
      const may = new Set(undated.filter((e) => e.actionKind === 'approval' || e.actionKind === 'both').map((e) => e.instanceId));
      const ask = new Map<string, string>();
      for (const e of undated) if (!may.has(e.instanceId) && !ask.has(e.instanceId)) ask.set(e.instanceId, e.id);
      await Promise.all(
        Array.from(ask, async ([instance, id]) => {
          const item = await workItemsAPI.get(id).catch(() => undefined);
          if (item?.can_write) may.add(instance);
        })
      );
      return may;
    }
  );
  const noDate = (entry: SearchEntry) => (
    <Show when={props.mode === 'needs' && writable()?.has(entry.instanceId)} fallback={<span style={VISUALLY_HIDDEN}>No due date</span>}>
      <AddDueDate itemId={entry.id} onSaved={refresh} onError={(err) => setQuickError(`${entry.id}: ${errorText(err)}`)} />
    </Show>
  );

  // The quick view's row, kept while the item drops out of the list after acting.
  const [drawerEntry, setDrawerEntry] = createSignal<SearchEntry | null>(null);
  const shownEntry = () => [...items(), ...(blocked()?.waiting ?? [])].find((i) => i.id === props.drawerItemId) ?? (drawerEntry()?.id === props.drawerItemId ? drawerEntry() : null);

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

  const titleLink = (entry: SearchEntry) => (
    <ItemLink href={props.itemHref(entry.id, entry.projectId)} onOpen={() => openDrawer(entry)}>
      {entry.title || entry.id}
    </ItemLink>
  );

  /** One row of the table. The Action Queue leaves the rest of an item to the quick view. */
  function row(entry: SearchEntry) {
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
            <Show when={props.mode === 'needs'} fallback={<strong>{titleLink(entry)}</strong>}>
              <span class="flow-aq-title" title={entry.title || undefined}>{titleLink(entry)}</span>
            </Show>
          </void-row-text>
          {note(entry)}
          <Show when={props.mode === 'all'}>
            <void-actions>
              <span data-void-type="caption" data-id-pill=""><ItemID id={entry.id} /></span>
              <TagList tags={entry.tags} />
            </void-actions>
          </Show>
        </td>
        <td class={props.mode === 'needs' ? 'flow-aq-board' : undefined}>
          <void-row-text>
            <span>{entry.projectName || entry.projectId}</span>
            <span data-void-type="caption">{entry.instanceName}</span>
          </void-row-text>
        </td>
        <td>
          <void-state color={toneColor(entry.tone)} data-step={entry.currentStepId}>
            {entry.status || entry.currentStepId}
          </void-state>
          <Show when={props.mode === 'all' && badge()}>
            {' '}
            <void-badge size="sm" color={badge()!.color} data-action-kind={entry.actionKind}>{badge()!.label}</void-badge>
          </Show>
        </td>
        <Show when={props.mode === 'all'}>
          <td data-assignee="">{assigneeLabel(directory()?.principals, entry.assignedAgentId)}</td>
        </Show>
        <td>
          <PriorityLabel priority={entry.priority} />
        </td>
        <td style={{ 'white-space': 'nowrap' }} data-due="">
          <Show when={dated(entry)} fallback={noDate(entry)}>
            <void-tooltip>
              <void-tooltip-trigger>
                <time datetime={entry.dueAt} tabindex={0} class={overdue(entry) ? 'flow-aq-overdue' : undefined}>{dueLabel(entry)}</time>
              </void-tooltip-trigger>
              <void-tooltip-content>{dueTitle(entry.dueAt)}</void-tooltip-content>
            </void-tooltip>
          </Show>
        </td>
        <Show when={props.mode === 'all'}>
          <td title={formatDateTime(timestampISO(entry.updatedAt))}>{formatShortDateTime(timestampISO(entry.updatedAt))}</td>
        </Show>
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
  }

  /** One row of a plain list, as on the phone: the title, and the rest in one line. */
  const lineRow = (entry: SearchEntry, facts: () => string[]) => (
    <li
      data-item={entry.id}
      onClick={(e: MouseEvent) => {
        if (!(e.target as Element).closest('a')) openDrawer(entry);
      }}
    >
      <div>
        <span class="flow-aq-title">{titleLink(entry)}</span>
        <span data-void-type="caption">
          {facts().filter(Boolean).join(', ')}
        </span>
        {note(entry)}
      </div>
      <svg viewBox="0 0 24 24" width="1.25em" height="1.25em" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <path d="M9 5l7 7l-7 7" />
      </svg>
    </li>
  );
  const project = (entry: SearchEntry) => entry.projectName || entry.projectId;
  const phoneRow = (entry: SearchEntry) => lineRow(entry, () => [project(entry), entry.status || entry.currentStepId, dated(entry) ? dueLabel(entry) : '']);
  /** One row of the group "Blocked", whose heading says the step but no day. */
  const blockedRow = (entry: SearchEntry) => lineRow(entry, () => [project(entry), dueDay(entry.dueAt)]);

  const heading = (s: Section) => (
    <>
      {s.label}
      {/* A group may go on on the next page. */}
      <Show when={pages() === 1}>
        <span class="flow-aq-count">{s.entries.length}</span>
      </Show>
    </>
  );

  return (
    <void-stack gap="stack">
      <void-page-head class="flow-aq-head">
        <h1>{props.mode === 'needs' ? 'Action Queue' : 'All Issues'}</h1>
        <void-actions>
          <void-button variant="outline" size={touch() ? 'lg' : 'sm'} data-action="open-board" onClick={() => props.onOpenBoard()}>
            Board
          </void-button>
          <void-button variant="outline" size={touch() ? 'lg' : 'sm'} data-action="refresh" onClick={refresh}>
            Refresh
          </void-button>
        </void-actions>
      </void-page-head>

      <div class={props.mode === 'needs' ? 'flow-aq-bar' : undefined}>
        <Show when={props.mode === 'needs'}>
          <void-segmented-control
            size="sm"
            class="flow-aq-due"
            aria-label="Show items that are due within"
            value={shownWindow() === undefined ? '' : toDueWithin(shownWindow()!)}
            ref={listen('void-change', (e: Event) => lookAhead(fromDueWithin(eventValue(e))))}
          >
            <For each={segments()} keyed={(h) => toDueWithin(h.window)}>
              {(h) => (
                <void-segmented-control-item value={toDueWithin(h().window)}>
                  <span>
                    {phone() ? (h().short ?? h().label) : h().label}
                    {/* There from the start, so the button keeps its width when the number arrives. */}
                    <Show when={!phone()}>
                      <span class="flow-aq-count">{countText(counts()?.get(h().window))}</span>
                    </Show>
                  </span>
                </void-segmented-control-item>
              )}
            </For>
          </void-segmented-control>
        </Show>
        <void-toolbar label="Issue filters" style={{ 'flex-wrap': 'nowrap' }}>
          <void-input
            type="search"
            size={touch() ? 'lg' : 'sm'}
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
          <Show when={props.mode === 'all'}>
            <void-select size="sm" aria-label="Queue" style={{ flex: '0 50 11rem', 'min-inline-size': '6rem' }}>
              <select data-queue-mode="" value={quick() ?? ''} onChange={(e: Event) => pickQuick((e.target as HTMLSelectElement).value)}>
                <Show when={!quick()}>
                  <option value="" selected>{props.filters.state === 'all' ? 'Any state' : `State: ${props.filters.state}`}</option>
                </Show>
                <For each={QUICK_FILTERS}>
                  {(o) => <option value={o.value} selected={o.value === quick()}>{o.label}</option>}
                </For>
              </select>
            </void-select>
          </Show>
          <FilterPopover size={touch() ? 'lg' : 'sm'} active={secondary()} onClear={clearAll}>
            <FacetSelect facet="project_id" label="Project" allLabel="All projects" value={props.filters.project_id} options={asOptions(projects())} onChange={(v) => setFilter('project_id', v)} />
            <FacetSelect facet="instance_id" label="Workflow" allLabel="All workflows" value={props.filters.instance_id} options={asOptions(visibleInstances())} onChange={(v) => setFilter('instance_id', v)} />
            <FacetSelect facet="template_id" label="Template" allLabel="All templates" value={props.filters.template_id} options={asOptions(templates())} onChange={(v) => setFilter('template_id', v)} />
            <AssigneeFilter value={props.filters.assignee ?? ''} directory={directory()} onChange={(v) => setFilter('assignee', v)} />
            <FacetSelect facet="priority" label="Priority" allLabel="Any priority" value={props.filters.priority} options={PRIORITIES.map((p) => ({ value: p, label: priorityName(p) }))} onChange={(v) => setFilter('priority', v)} />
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
            <FacetSelect facet="sort" label="Sort" allLabel={SORTS.find((s) => s.value === defaultSort(props.mode))!.label} value={effectiveFilters(props.mode, props.filters).sort} options={SORTS.filter((s) => s.value !== defaultSort(props.mode))} onChange={(v) => setFilter('sort', v)} />
          </FilterPopover>
        </void-toolbar>
      </div>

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
      <Show when={!results() && !results.error}>
        <void-skeleton shape="text" data-loading="" />
      </Show>

      <Show when={results()}>
        <Show
          when={items().length > 0}
          fallback={
            <void-empty bordered size="sm" data-empty="">
              <Show
                when={chips().length === 0 || later() > 0}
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
                  <Show
                    when={range()}
                    fallback={
                      <>
                        <h3>Nothing needs your action</h3>
                        <p>Items assigned to you or waiting for your approval show up here.</p>
                      </>
                    }
                  >
                    <h3>Nothing due in the next {range()}</h3>
                  </Show>
                </Show>
              </Show>
            </void-empty>
          }
        >
          <Show when={props.mode === 'needs' && phone()} fallback={
            <void-table compact hoverable sticky-header={!grouped() || undefined} manual stack={props.mode === 'all' ? ALL_STACK : '48rem'} class={grouped() ? 'flow-aq-grouped' : props.mode === 'all' ? 'flow-aq-all' : undefined} aria-label={props.mode === 'needs' ? 'Action queue' : 'All issues'}>
              <table>
                <thead>
                  <tr>
                    <th data-stack="title">Item</th>
                    <th>Project / Workflow</th>
                    <th>Step</th>
                    <Show when={props.mode === 'all'}><th>Assignee</th></Show>
                    <th>Priority</th>
                    <th>Due</th>
                    <Show when={props.mode === 'all'}><th>Updated</th></Show>
                    <th data-stack="actions">Actions</th>
                  </tr>
                </thead>
                <For each={sections()} keyed={(s) => s.key}>
                  {(s) => (
                    <tbody data-group={s().label}>
                      <Show when={s().label}>
                        <tr data-heading="">
                          <th colspan={6} scope="rowgroup" class={s().overdue ? 'flow-aq-overdue' : undefined}>{heading(s())}</th>
                        </tr>
                      </Show>
                      <For each={s().entries}>{row}</For>
                    </tbody>
                  )}
                </For>
              </table>
            </void-table>
          }>
            <div class="flow-aq-list">
              <For each={sections()} keyed={(s) => s.key}>
                {(s) => (
                  <section data-group={s().label}>
                    <Show when={s().label}>
                      <h2 class={s().overdue ? 'flow-aq-overdue' : undefined}>{heading(s())}</h2>
                    </Show>
                    <ul><For each={s().entries}>{phoneRow}</For></ul>
                  </section>
                )}
              </For>
            </div>
          </Show>
        </Show>
        <Show when={later() > 0}>
          <p class="flow-aq-more" data-later="">
            {later()} more {later() === 1 ? 'is' : 'are'} due later.
            <button type="button" data-action="show-all-due" onClick={() => lookAhead(null)}>Show all</button>
          </p>
        </Show>
        <Show when={blocked()?.count}>
          {(count) => (
            <div class="flow-aq-blocked" data-blocked="">
              <button
                type="button"
                class="flow-aq-quiet"
                data-action="toggle-blocked"
                aria-expanded={blockedOpen() ? 'true' : 'false'}
                onClick={() => setBlockedOpen(!blockedOpen())}
              >
                <svg viewBox="0 0 24 24" width="1em" height="1em" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d={blockedOpen() ? 'M5 9l7 7l7-7' : 'M9 5l7 7l-7 7'} />
                </svg>
                Blocked <span class="flow-aq-count">{count()}</span>
              </button>
              <Show when={blockedOpen()}>
                <div class="flow-aq-list"><ul><For each={blocked()?.waiting}>{blockedRow}</For></ul></div>
              </Show>
            </div>
          )}
        </Show>
        <Show when={total() > 0 && (props.mode === 'all' || pages() > 1)}>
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

      <QuickView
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
