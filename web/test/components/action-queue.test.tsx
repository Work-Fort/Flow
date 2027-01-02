// SPDX-License-Identifier: Apache-2.0
import { formatDateTime, formatShortDate } from '../../src/lib/datetime';
import { render } from '@solidjs/web';
import { createSignal, flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ActionQueue, type QueueNavigation } from '../../src/components/action-queue';
import type { QueueFilters } from '../../src/lib/deeplink';
import type { QueueMode } from '../../src/lib/queue-filters';
import { resetPrincipalsCache } from '../../src/stores/principals';
import { click, crowdedRows, input, mockFetch, stubClipboard, tick, type Call } from '../helpers';

const HA = 'tpl_builtin_human_action';

const humanAction = {
  id: HA,
  name: 'human-action',
  description: '',
  version: 1,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  steps: [
    { id: 'stp_ha_open', template_id: HA, key: 'open', name: 'Open', type: 'task', position: 0 },
    { id: 'stp_ha_done', template_id: HA, key: 'done', name: 'Done', type: 'task', position: 2 },
    { id: 'stp_ha_declined', template_id: HA, key: 'declined', name: 'Declined', type: 'task', position: 3 },
    { id: 'stp_ha_blocked', template_id: HA, key: 'blocked', name: 'Blocked', type: 'task', position: 1 },
  ],
  transitions: [
    { id: 'trn_ha_complete', template_id: HA, key: 'complete', name: 'Complete', from_step_id: 'stp_ha_open', to_step_id: 'stp_ha_done' },
    { id: 'trn_ha_decline', template_id: HA, key: 'decline', name: 'Decline', from_step_id: 'stp_ha_open', to_step_id: 'stp_ha_declined' },
    { id: 'trn_ha_block', template_id: HA, key: 'block', name: 'Block', from_step_id: 'stp_ha_open', to_step_id: 'stp_ha_blocked' },
  ],
  integration_hooks: [{ id: 'ih_ha_block_reason', transition_id: 'trn_ha_block', action: 'require_reason' }],
};

const gated = {
  ...humanAction,
  id: 'tpl_gate',
  name: 'sdlc',
  steps: [
    { id: 'stp_dev', template_id: 'tpl_gate', key: 'dev', name: 'Dev', type: 'task', position: 0 },
    { id: 'stp_review', template_id: 'tpl_gate', key: 'review', name: 'Review', type: 'gate', position: 1 },
    { id: 'stp_merged', template_id: 'tpl_gate', key: 'merged', name: 'Merged', type: 'task', position: 2 },
  ],
  transitions: [
    { id: 'trn_submit', template_id: 'tpl_gate', key: 'submit', name: 'Submit', from_step_id: 'stp_dev', to_step_id: 'stp_review' },
    { id: 'trn_merge', template_id: 'tpl_gate', key: 'merge', name: 'Merge', from_step_id: 'stp_review', to_step_id: 'stp_merged' },
  ],
};

const instances = [
  { id: 'ins_ha', template_id: HA, project_id: 'prj_ops', name: 'ops-tasks', status: 'active' },
  { id: 'ins_dev', template_id: 'tpl_gate', project_id: 'prj_flow', name: 'flow-sdlc', status: 'active' },
];

const principals = [
  { kind: 'user', principal: 'sub-kaz', username: 'kaz', display_name: 'Kaz Walker', enabled: true },
  { kind: 'agent', principal: 'agt_dev', username: 'flow-dev', display_name: 'Flow Dev', enabled: true },
];

function entry(over: Record<string, unknown> = {}) {
  return {
    id: 'wi_1',
    title: 'Rotate the key',
    instance_id: 'ins_ha',
    instance_name: 'ops-tasks',
    project_id: 'prj_ops',
    project_name: 'Ops',
    template_id: HA,
    template_key: 'human-action',
    current_step_id: 'stp_ha_open',
    status: 'Open',
    tone: 'info',
    step_type: 'task',
    is_terminal: false,
    assigned_agent_id: 'sub-kaz',
    action_kind: 'assigned',
    priority: 'high',
    due_at: '2026-12-24T09:00:00Z',
    url: '/flow/work-items/wi_1?project_id=prj_ops',
    updated_at: '2026-12-18T10:00:00Z',
    ...over,
  };
}

function fullItem(over: Record<string, unknown> = {}) {
  return {
    id: 'wi_1',
    instance_id: 'ins_ha',
    title: 'Rotate the key',
    description: 'Rotate the staging key.',
    current_step_id: 'stp_ha_open',
    assigned_agent_id: 'sub-kaz',
    priority: 'high',
    fields: {
      instructions: 'Use the vault CLI.',
      requester: 'agt_dev',
      due_at: '2026-12-24T09:00:00Z',
      action_urls: [{ label: 'Runbook', url: 'https://example.com/runbook' }, { label: 'Evil', url: 'javascript:alert(1)' }],
      ticket: 'OPS-7',
    },
    created_at: '2026-12-17T00:00:00Z',
    updated_at: '2026-12-18T10:00:00Z',
    ...over,
  };
}

interface Opts {
  items?: ReturnType<typeof entry>[];
  total?: number;
  directory?: { principals: unknown[]; available: boolean };
  item?: ReturnType<typeof fullItem>;
  /** The stored badge_due_within. */
  within?: string;
  /** The total of a one-row count, by due_within ('all' without one). */
  counts?: Record<string, number>;
  /** The caller's items at the blocked step, and their reasons by ID. */
  blocked?: ReturnType<typeof entry>[];
  blockedTotal?: number;
  reasons?: Record<string, string>;
}

function routes(opts: Opts = {}) {
  let item = opts.item ?? fullItem();
  let items = opts.items ?? [entry()];
  return mockFetch((c) => {
    const [path] = c.url.split('?');
    if (path === '/v1/principals') return { body: opts.directory ?? { principals, available: true } };
    if (path === '/v1/projects') return { body: [{ id: 'prj_ops', name: 'Ops' }, { id: 'prj_flow', name: 'Flow' }] };
    if (path === '/v1/instances') return { body: instances };
    if (path === '/v1/templates') return { body: [humanAction, gated] };
    if (path === '/v1/me/preferences') return { body: { preferences: opts.within ? { badge_due_within: opts.within } : {} } };
    if (path === '/v1/items' && opts.counts && params(c).limit === '1') return { body: { total: opts.counts[params(c).due_within ?? 'all'] } };
    if (path === '/v1/items' && params(c).step_id === 'stp_ha_blocked') return { body: { items: opts.blocked ?? [], total: opts.blockedTotal ?? opts.blocked?.length ?? 0 } };
    const past = path.match(/^\/v1\/items\/(\w+)\/history$/);
    if (past && opts.reasons) {
      const reason = opts.reasons[past[1]];
      return reason === undefined
        ? { status: 500, body: { detail: 'no' } }
        : { body: [
            { id: 'h2', to_step_id: 'stp_ha_blocked', reason, timestamp: '2026-12-19T00:00:00Z' },
            { id: 'h1', to_step_id: 'stp_ha_blocked', reason: 'an older reason', timestamp: '2026-12-18T00:00:00Z' },
          ] };
    }
    if (path === '/v1/items') return { body: { ...(items.length ? { items } : {}), total: opts.total ?? items.length } };
    if (path === '/v1/instances/ins_ha') return { body: instances[0] };
    if (path === '/v1/instances/ins_dev') return { body: instances[1] };
    if (path === `/v1/templates/${HA}`) return { body: humanAction };
    if (path === '/v1/templates/tpl_gate') return { body: gated };
    if (path === '/v1/items/wi_1') {
      if (c.method === 'PATCH') {
        const b = c.body as { fields_patch?: Record<string, unknown>; assigned_agent_id?: string };
        item = {
          ...item,
          ...(b.assigned_agent_id !== undefined ? { assigned_agent_id: b.assigned_agent_id } : {}),
          fields: { ...item.fields, ...(b.fields_patch ?? {}) },
          updated_at: '2026-12-19T00:00:00Z',
        };
      }
      return { body: item };
    }
    const act = path.match(/^\/v1\/items\/wi_1\/(transition|approve|reject)$/);
    if (act) {
      const to = act[1] === 'transition' ? ((c.body as { transition_id: string }).transition_id === 'trn_ha_decline' ? 'stp_ha_declined' : 'stp_ha_done') : act[1] === 'approve' ? 'stp_merged' : 'stp_dev';
      item = { ...item, current_step_id: to, updated_at: '2026-12-19T01:00:00Z' };
      items = [];
      return { body: item };
    }
    return undefined;
  });
}

let el: HTMLElement;
let dispose: (() => void) | undefined;
let navs: { change: QueueNavigation; history: string }[];
let summaryRefreshes: number;
let opened: string[];

function mount(init: { mode?: QueueMode; filters?: QueueFilters; drawer?: string | null } = {}) {
  navs = [];
  summaryRefreshes = 0;
  opened = [];
  el = document.createElement('div');
  document.body.append(el);
  dispose = render(() => {
    const [filters, setFilters] = createSignal<QueueFilters>(init.filters ?? {});
    const [drawer, setDrawer] = createSignal<string | null>(init.drawer ?? null);
    return (
      <ActionQueue
        mode={init.mode ?? 'needs'}
        filters={filters()}
        drawerItemId={drawer()}
        onNavigate={(change, history) => {
          navs.push({ change, history });
          if (change.filters) setFilters(change.filters);
          if (change.drawerItemId !== undefined) setDrawer(change.drawerItemId);
        }}
        onSummaryChanged={() => summaryRefreshes++}
        itemHref={(id, p) => `/flow/work-items/${id}${p ? `?project_id=${p}` : ''}`}
        onOpenDetail={(id) => opened.push(id)}
        onOpenBoard={() => opened.push('board')}
      />
    );
  }, el);
}

const q = <T extends Element = HTMLElement>(sel: string) => el.querySelector(sel) as T | null;
const allSearches = (calls: Call[]) => calls.filter((c) => c.url.startsWith('/v1/items?') || c.url === '/v1/items');
/** The searches of the page itself, without the one-row counts of each window. */
const searches = (calls: Call[]) => allSearches(calls).filter((c) => params(c).limit !== '1' && params(c).step_id !== 'stp_ha_blocked');
function params(c: Call): Record<string, string> {
  const out: Record<string, string> = {};
  new URLSearchParams(c.url.split('?')[1] ?? '').forEach((v, k) => (out[k] = v));
  return out;
}

beforeEach(() => {
  resetPrincipalsCache();
});

afterEach(() => {
  dispose?.();
  dispose = undefined;
  el?.remove();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe('ActionQueue', () => {
  it('shows only the day an item is due, and the time on hover or focus', async () => {
    routes();
    mount({ mode: 'all' });
    await tick();
    const cell = q('td[data-due]')!;
    const day = cell.querySelector('void-tooltip-trigger > time')!;
    expect(day.textContent).toBe(formatShortDate('2026-12-24T09:00:00Z'));
    expect(day.textContent).not.toContain(':');
    expect(day.getAttribute('tabindex')).toBe('0');
    expect(cell.querySelector('void-tooltip-content')!.textContent).toBe(formatDateTime('2026-12-24T09:00:00Z'));
  });

  it('leaves the due cell empty without a date, and says so to screen readers', async () => {
    routes({ items: [entry({ due_at: undefined })] });
    mount({ mode: 'all' });
    await tick();
    const cell = q('td[data-due]')!;
    expect(cell.textContent!.trim()).toBe('No due date');
    expect(cell.querySelector('span')!.getAttribute('style')).toContain('clip-path');
    expect(cell.querySelector('time, void-tooltip')).toBeNull();
    expect(el.textContent).not.toContain('\u2014');
  });

  it('lists the caller\'s items with resolved names, and leaves the rest to the quick view', async () => {
    const calls = routes({ items: [entry({ tags: ['docs'] })] });
    mount();
    await tick();
    expect(params(searches(calls)[0])).toEqual({ needs_my_action: 'true', sort: 'due_asc', limit: '25' });
    expect(q('h1')!.textContent).toBe('Action Queue');
    expect(crowdedRows(el)).toEqual([]);
    const table = q('void-table')!;
    for (const a of ['compact', 'hoverable', 'manual']) expect(table.hasAttribute(a)).toBe(true);
    const row = q('tr[data-item="wi_1"]')!;
    expect(row.querySelector('[data-id-pill], [data-item-id], void-tag, [data-action-kind]')).toBeNull();
    expect(Array.from(row.querySelectorAll('void-badge')).map((b) => b.textContent)).toEqual(['High']);
    const title = row.querySelector('.flow-aq-title')!;
    expect([title.textContent, title.getAttribute('title')]).toEqual(['Rotate the key', 'Rotate the key']);
    expect(row.querySelector('strong')).toBeNull();
    expect(row.textContent).toContain('Ops');
    expect(row.textContent).toContain('ops-tasks');
    expect(row.querySelector('a[data-action="open-item"]')!.getAttribute('href')).toBe('/flow/work-items/wi_1?project_id=prj_ops');
  });

  it('keeps the assignee, the update time and the Queue menu on All Issues only', async () => {
    const heads = () => Array.from(el.querySelectorAll('thead th')).map((h) => h.textContent);
    routes();
    mount({ mode: 'all' });
    await tick();
    expect(heads()).toEqual(['Item', 'Project / Workflow', 'Step', 'Assignee', 'Priority', 'Due', 'Updated', 'Actions']);
    expect(el.querySelectorAll('tbody td')).toHaveLength(8);
    expect(q('[data-assignee]')!.textContent).toBe('Kaz Walker');
    // The Action Queue has its own entry in the sidebar.
    expect(Array.from(el.querySelectorAll('select[data-queue-mode] option')).map((o) => o.textContent)).toEqual(['All open', 'Assigned to me']);
    expect(q('[data-total]')!.textContent).toBe('1 to 1 of 1');
    expect(q('void-segmented-control, [data-heading]')).toBeNull();
    dispose!();
    el.remove();

    routes();
    mount();
    await tick();
    expect(heads()).toEqual(['Item', 'Project / Workflow', 'Step', 'Priority', 'Due', 'Actions']);
    expect(el.querySelectorAll('tbody td')).toHaveLength(6);
    expect(q('[data-assignee], [data-queue-mode]')).toBeNull();
  });

  it('copies the ID of a row in one click, without opening the row', async () => {
    const copied = stubClipboard();
    routes({ items: [entry({ id: 'wi_3a91c0de' })] });
    mount({ mode: 'all' });
    await tick();
    const before = navs.length;
    const pill = q('tr[data-item="wi_3a91c0de"] [data-id-pill]')!;
    const button = pill.querySelector('button[data-action="copy-id"]')!;
    const result = pill.querySelector('[role="status"]')!;
    expect(button.getAttribute('aria-label')).toBe('Copy ID wi_3a91c0de');
    expect(button.getAttribute('title')).toBe('Copy ID');
    expect(result.textContent).toBe('');
    // The ID and the icon are one button.
    click(button.querySelector('[data-item-id]'));
    await tick();
    expect(copied).toEqual(['wi_3a91c0de']);
    click(button.querySelector('svg'));
    await tick();
    expect(copied).toEqual(['wi_3a91c0de', 'wi_3a91c0de']);
    expect(result.textContent).toBe('Copied');
    // Tapping the result opens nothing either.
    click(result);
    await tick();
    expect(navs).toHaveLength(before);
    expect(q('void-dialog[data-quick-view]')!.hasAttribute('open')).toBe(false);
  });

  it('has an empty state', async () => {
    routes({ items: [] });
    mount();
    await tick();
    expect(q('[data-empty]')!.textContent).toContain('Nothing needs your action');
  });

  it('shows the step as a dot and a word, so only action and priority are badges', async () => {
    routes({
      items: [
        entry({ action_kind: 'approval', step_type: 'gate', status: 'Review', tone: 'warning' }),
        entry({ id: 'wi_2', status: 'Failed', tone: 'danger', action_kind: '' }),
        entry({ id: 'wi_3', status: '', tone: '', action_kind: '' }),
      ],
    });
    mount({ mode: 'all' });
    await tick();
    const state = (id: string) => q(`tr[data-item="${id}"] void-state`)!;
    expect(['wi_1', 'wi_2', 'wi_3'].map((id) => [state(id).textContent, state(id).getAttribute('color')])).toEqual([
      ['Review', 'warning'],
      ['Failed', 'error'],
      ['stp_ha_open', 'default'],
    ]);
    const badges = (id: string) => Array.from(el.querySelectorAll(`tr[data-item="${id}"] void-badge`)).map((b) => b.textContent);
    expect(badges('wi_1')).toEqual(['Awaiting Approval', 'High']);
    expect(badges('wi_2')).toEqual(['High']);
  });

  it('colours only high and critical priorities', async () => {
    routes({ items: ['low', 'normal', 'high', 'critical'].map((priority) => entry({ id: `wi_${priority}`, priority })) });
    mount({ mode: 'all' });
    await tick();
    const shown = ['low', 'normal', 'high', 'critical'].map((p) => {
      const l = q(`tr[data-item="wi_${p}"] [data-priority]`)!;
      return [l.textContent, l.tagName, l.getAttribute('color')];
    });
    expect(shown).toEqual([
      ['Low', 'SPAN', null],
      ['Normal', 'SPAN', null],
      ['High', 'VOID-BADGE', 'warning'],
      ['Critical', 'VOID-BADGE', 'error'],
    ]);
  });

  it('shows titles bold, as row text without an underline', async () => {
    routes();
    mount({ mode: 'all' });
    await tick();
    expect(q('td > void-row-text > strong > a[data-action="open-item"]')!.textContent).toBe('Rotate the key');
  });

  it('keeps 24px around the toolbar', async () => {
    routes();
    mount({ mode: 'all' });
    await tick();
    const stack = q('void-toolbar')!.parentElement!.parentElement!;
    expect([stack.tagName, stack.getAttribute('gap')]).toEqual(['VOID-STACK', 'stack']);
    expect(stack.contains(q('void-table'))).toBe(true);
  });

  it('shows the tags of each item on All Issues', async () => {
    routes({ items: [entry({ tags: ['docs', 'ga'] }), entry({ id: 'wi_2' })] });
    mount({ mode: 'all' });
    await tick();
    const tags = (id: string) => Array.from(el.querySelectorAll(`tr[data-item="${id}"] void-tag`)).map((t) => t.textContent);
    expect(tags('wi_1')).toEqual(['docs', 'ga']);
    expect(tags('wi_2')).toEqual([]);
  });

  it('searches every issue in All Issues mode', async () => {
    const calls = routes();
    mount({ mode: 'all', filters: { action_kind: 'approval' } });
    await tick();
    expect(q('h1')!.textContent).toBe('All Issues');
    expect(params(searches(calls)[0])).toEqual({ state: 'open', limit: '25' });
    expect(q('[data-filter="action_kind"]')).toBeNull();
    input(q('select[data-queue-mode]'), 'mine');
    expect(navs.at(-1)).toEqual({ change: { filters: { action_kind: 'approval', assignee: 'me' }, drawerItemId: null }, history: 'push' });
    await tick();
    expect(params(searches(calls).at(-1)!)).toEqual({ assignee: 'me', state: 'open', limit: '25' });
  });

  it('applies facets from the filter bar and re-queries', async () => {
    const calls = routes();
    mount();
    await tick();
    input(q('select[data-filter="priority"]'), 'critical');
    expect(navs.at(-1)).toEqual({ change: { filters: { priority: 'critical' } }, history: 'replace' });
    input(q('select[data-filter="project_id"]'), 'prj_flow');
    // Workflows narrow to the chosen project.
    const workflows = Array.from(q('select[data-filter="instance_id"]')!.querySelectorAll('option')).map((o) => o.value);
    expect(workflows).toEqual(['', 'ins_dev']);
    input(q('select[data-filter="action_kind"]'), 'approval');
    input(q('select[data-filter="sort"]'), 'priority_desc');
    await tick();
    expect(params(searches(calls).at(-1)!)).toEqual({
      project_id: 'prj_flow',
      priority: 'critical',
      action_kind: 'approval',
      sort: 'priority_desc',
      needs_my_action: 'true',
      limit: '25',
    });
  });

  it('counts the secondary filters on their button and clears them', async () => {
    routes({ items: [] });
    mount({ mode: 'all', filters: { q: 'key', assignee: 'me', priority: 'high' } });
    await tick();
    expect(q<HTMLSelectElement>('select[data-queue-mode]')!.value).toBe('mine');
    // The search text and the quick filter are in sight already.
    expect(q('[data-action="filters"]')!.textContent).toBe('Filters (1)');
    expect(q('[data-empty] h3')!.textContent).toBe('No work items match the current filters.');
    click(q('[data-empty] [data-action="clear-empty"]'));
    expect(navs.at(-1)!.change.filters).toEqual({ assignee: 'me' });
    expect(q('[data-action="filters"]')!.textContent).toBe('Filters');
    input(q('select[data-queue-mode]'), 'open');
    await tick();
    expect(q('[data-empty] h3')!.textContent).toBe('No work items yet.');
  });

  it('says so when closed items show, instead of "All open"', async () => {
    routes();
    mount({ mode: 'all', filters: { state: 'closed' } });
    await tick();
    expect(q('select[data-queue-mode] option')!.textContent).toBe('State: closed');
    input(q('select[data-queue-mode]'), 'open');
    expect(navs.at(-1)!.change).toEqual({ filters: {}, drawerItemId: null });
  });

  it('filters by tags that must all match', async () => {
    const calls = routes();
    mount();
    await tick();
    q('void-input[data-filter="tag"]')!.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'GA, docs' } }));
    await tick();
    expect(navs.at(-1)!.change.filters).toEqual({ tag: 'docs,ga' });
    expect(params(searches(calls).at(-1)!)).toMatchObject({ tag: 'docs,ga' });
  });

  it('debounces typing in the search box and commits on change', async () => {
    routes();
    mount();
    await tick();
    const box = q('void-input[data-filter="q"]')!;
    box.dispatchEvent(new CustomEvent('void-input', { detail: { value: 'rot' } }));
    flush();
    expect(navs).toHaveLength(0);
    await tick(350);
    expect(navs.at(-1)!.change.filters).toEqual({ q: 'rot' });
    box.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'rotate' } }));
    flush();
    expect(navs.at(-1)!.change.filters).toEqual({ q: 'rotate' });
  });

  it('renders removable chips that leave removal to Solid state', async () => {
    routes();
    mount({ filters: { assignee: 'agt_dev', priority: 'high', q: 'key' } });
    await tick();
    const chips = Array.from(el.querySelectorAll('void-tag[removable]'));
    expect(chips.map((c) => c.textContent)).toEqual(['Search: key', 'Assignee: Flow Dev', 'Priority: High']);
    const prio = q('void-tag[data-chip="priority"]')!;
    const ev = new CustomEvent('void-remove', { bubbles: true, cancelable: true });
    prio.dispatchEvent(ev);
    flush();
    expect(ev.defaultPrevented).toBe(true);
    expect(navs.at(-1)).toEqual({ change: { filters: { assignee: 'agt_dev', q: 'key' } }, history: 'push' });
    expect(Array.from(el.querySelectorAll('void-tag')).map((c) => c.getAttribute('data-chip'))).toEqual(['q', 'assignee']);

    click(q('void-button[data-action="clear-filters"]'));
    expect(navs.at(-1)!.change.filters).toEqual({});
    expect(el.querySelectorAll('void-tag')).toHaveLength(0);
  });

  it('pages with limit and offset', async () => {
    const calls = routes({ total: 60 });
    mount({ mode: 'all' });
    await tick();
    const pager = q('void-pagination')!;
    expect(pager.getAttribute('total')).toBe('3');
    const ev = new CustomEvent('void-change', { detail: { value: 3 }, cancelable: true });
    pager.dispatchEvent(ev);
    flush();
    expect(navs.at(-1)).toEqual({ change: { filters: { offset: '50' } }, history: 'push' });
    await tick();
    expect(params(searches(calls).at(-1)!)).toEqual({ state: 'open', limit: '25', offset: '50' });
  });

  it('shows an error with a retry', async () => {
    mockFetch((c) => (c.url.startsWith('/v1/items') ? { status: 500, body: { detail: 'boom' } } : { body: [] }));
    mount();
    await tick();
    expect(q('void-banner[color="error"]')!.textContent).toContain('boom');
  });

  it('completes a human-action item from its row', async () => {
    const calls = routes();
    mount();
    await tick();
    click(q('tr[data-item="wi_1"] void-button[data-action="quick-complete"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/items/wi_1/transition')!.body).toEqual({ transition_id: 'trn_ha_complete' });
    expect(summaryRefreshes).toBe(1);
    expect(searches(calls)).toHaveLength(2);
  });

  it('opens the board', async () => {
    routes();
    mount();
    await tick();
    click(q('void-button[data-action="open-board"]'));
    expect(opened).toEqual(['board']);
  });
});

describe('due window', () => {
  const COUNTS = { '86400s': 2, '259200s': 6, '604800s': 9, '2592000s': 14, all: 17 };
  const bar = () => q('void-segmented-control')!;
  const segments = () => Array.from(bar().querySelectorAll('void-segmented-control-item')).map((s) => s.textContent);
  const pick = async (value: string) => {
    bar().dispatchEvent(new CustomEvent('void-change', { detail: { value } }));
    flush();
    await tick();
  };
  const day = (days: number, hour = 12) => {
    const d = new Date();
    d.setDate(d.getDate() + days);
    d.setHours(hour, 0, 0, 0);
    return d.toISOString();
  };
  const headings = () => Array.from(el.querySelectorAll('tr[data-heading]')).map((h) => h.textContent);
  const row = (id: string) => q(`tr[data-item="${id}"]`)!;
  const undated = (over: Record<string, unknown> = {}) => entry({ due_at: undefined, ...over });
  const phone = () => vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));

  it('opens with the saved default and a count on each button', async () => {
    const calls = routes({ within: '259200s', counts: COUNTS });
    mount();
    await tick();
    expect(searches(calls).map(params)).toEqual([{ needs_my_action: 'true', sort: 'due_asc', due_within: '259200s', limit: '25' }]);
    expect(bar().getAttribute('value')).toBe('259200s');
    expect(segments()).toEqual(['24 hours2', '3 days6', 'Week9', 'Month14', 'All17']);
  });

  it('has room for each number before it is there', async () => {
    let answer!: () => void;
    const held = new Promise<void>((resolve) => (answer = resolve));
    routes({ counts: { ...COUNTS, all: 1234 } });
    const respond = globalThis.fetch;
    vi.stubGlobal('fetch', async (url: RequestInfo | URL, init?: RequestInit) => {
      if (String(url instanceof Request ? url.url : url).includes('limit=1&') || /limit=1$/.test(String(url instanceof Request ? url.url : url))) await held;
      return respond(url, init);
    });
    mount();
    await tick();
    const slots = () => Array.from(bar().querySelectorAll('.flow-aq-count'));
    const before = slots();
    expect(before.map((s) => s.textContent)).toEqual(['', '', '', '', '']);
    answer();
    await tick();
    expect(slots()).toEqual(before);
    expect(slots().map((s) => s.textContent)).toEqual(['2', '6', '9', '14', '1k+']);
  });

  it('shows everything without a default, or when it can not be read', async () => {
    for (const status of [200, 500]) {
      const calls = mockFetch((c) => {
        if (c.url === '/v1/me/preferences') return { status, body: {} };
        return { body: c.url.startsWith('/v1/items') ? { items: [entry()], total: 1 } : [] };
      });
      mount();
      await tick();
      expect(bar().getAttribute('value')).toBe('all');
      expect(params(searches(calls)[0]).due_within).toBeUndefined();
      expect(q('[data-item="wi_1"]')).not.toBeNull();
      if (status === 200) {
        dispose!();
        el.remove();
      }
    }
  });

  it('looks ahead without saving, and back', async () => {
    const calls = routes({ within: '86400s', counts: COUNTS });
    mount({ filters: { priority: 'high', offset: '25' } });
    await tick();
    await pick('604800s');
    expect(navs.at(-1)).toEqual({ change: { filters: { priority: 'high', due_within: '604800s' } }, history: 'push' });
    expect(params(searches(calls).at(-1)!).due_within).toBe('604800s');
    await pick('all');
    expect(navs.at(-1)!.change.filters).toEqual({ priority: 'high', due_within: 'all' });
    expect(params(searches(calls).at(-1)!).due_within).toBeUndefined();
    await pick('86400s');
    expect(navs.at(-1)!.change.filters).toEqual({ priority: 'high' });
    expect(calls.filter((c) => c.method !== 'GET')).toEqual([]);
    expect(el.querySelectorAll('[data-chip="due_within"]')).toHaveLength(0);
  });

  it('counts under the search and filters', async () => {
    const calls = routes({ within: '86400s', counts: COUNTS });
    mount({ filters: { q: 'key', priority: 'high', offset: '25', due_within: 'all' } });
    await tick();
    const counted = allSearches(calls).map(params).filter((p) => p.limit === '1');
    expect(counted.map((p) => p.due_within ?? 'all')).toEqual(Object.keys(COUNTS));
    for (const p of counted) expect(p).toMatchObject({ q: 'key', priority: 'high', needs_my_action: 'true' });
    expect(counted.some((p) => 'offset' in p)).toBe(false);
  });

  it('keeps a default that is no preset within reach', async () => {
    routes({ within: '3600s', counts: { ...COUNTS, '3600s': 1 } });
    mount();
    await tick();
    expect(bar().getAttribute('value')).toBe('3600s');
    await pick('604800s');
    expect(segments()[0]).toBe('1 hour1');
  });

  it('groups by day, overdue in red first and no due date last', async () => {
    routes({
      items: [
        entry({ id: 'wi_old', due_at: day(-1) }),
        entry({ id: 'wi_tomorrow', due_at: day(1) }),
        entry({ id: 'wi_third', due_at: day(3) }),
        entry({ id: 'wi_far', due_at: day(20) }),
        undated({ id: 'wi_none' }),
      ],
    });
    mount();
    await tick();
    const weekday = new Intl.DateTimeFormat(undefined, { weekday: 'long' }).format(new Date(day(3)));
    expect(headings()).toEqual(['Overdue1', 'Tomorrow1', `${weekday}1`, `${formatShortDate(day(20))}1`, 'No due date1']);
    expect(q('tr[data-heading] th')!.className).toContain('overdue');
    expect(row('wi_old').querySelector('time')!.textContent).toBe('Yesterday');
    expect(row('wi_old').querySelector('time')!.className).toContain('overdue');
    expect(row('wi_tomorrow').querySelector('time')!.className).not.toContain('overdue');
  });

  it('does not group another order, and leaves out counts that may go on on the next page', async () => {
    routes({ items: [entry({ due_at: day(-1) })], total: 60 });
    mount();
    await tick();
    expect(headings()).toEqual(['Overdue']);
    input(q('select[data-filter="sort"]'), 'priority_desc');
    await tick();
    expect(headings()).toEqual([]);
    expect(row('wi_1').querySelector('time')!.textContent).toBe(formatShortDate(day(-1)));
  });

  it('says how many are due later and shows them all', async () => {
    routes({ within: '259200s', counts: COUNTS });
    mount();
    await tick();
    expect(q('[data-later]')!.textContent).toBe('11 more are due later.Show all');
    click(q('[data-action="show-all-due"]'));
    await tick();
    expect(navs.at(-1)!.change.filters).toEqual({ due_within: 'all' });
    expect(q('[data-later]')).toBeNull();
  });

  it('names an empty range, and what is due after it', async () => {
    routes({ within: '86400s', items: [], counts: { ...COUNTS, '86400s': 0, all: 11 } });
    mount();
    await tick();
    expect(q('[data-empty]')!.textContent).toBe('Nothing due in the next 24 hours');
    expect(q('[data-later]')!.textContent).toContain('11 more are due later.');
    await pick('2592000s');
    expect(q('[data-empty]')!.textContent).toBe('Nothing due in the next month');
    dispose!();
    el.remove();

    routes({ within: '86400s', items: [] });
    mount({ filters: { priority: 'high' } });
    await tick();
    expect(q('[data-empty] h3')!.textContent).toBe('No work items match the current filters.');
  });

  it('offers a date only to those who may change the item', async () => {
    for (const can_write of [true, false]) {
      const calls = routes({ items: [undated(), undated({ id: 'wi_2' })], item: { ...fullItem(), can_write } as ReturnType<typeof fullItem> });
      mount();
      await tick(40);
      expect(el.querySelectorAll('[data-action="add-due-date"]')).toHaveLength(can_write ? 2 : 0);
      // One answer holds for the whole instance; /v1/items/wi_2 is not asked for.
      expect(calls.filter((c) => /^\/v1\/items\/wi_/.test(c.url))).toHaveLength(1);
      dispose!();
      el.remove();
    }
  });

  it('saves the picked day', async () => {
    const calls = routes({ items: [undated({ action_kind: 'approval' })] });
    mount();
    await tick();
    const popover = row('wi_1').querySelector('void-popover')!;
    popover.dispatchEvent(new CustomEvent('void-open'));
    flush();
    popover.querySelector('void-calendar')!.dispatchEvent(new CustomEvent('void-change', { detail: { value: '2099-03-04' } }));
    await tick();
    const patch = calls.find((c) => c.method === 'PATCH')!;
    expect([patch.url, patch.body]).toEqual(['/v1/items/wi_1', { fields_patch: { due_at: new Date(2099, 2, 4, 23, 59).toISOString() } }]);
    expect(summaryRefreshes).toBe(1);
    expect(navs).toEqual([]);
  });

  it('is a plain list on a phone, with short names and no date control', async () => {
    phone();
    const calls = routes({ items: [entry({ due_at: day(-1) }), undated({ id: 'wi_2', action_kind: 'approval' })], counts: COUNTS });
    mount();
    await tick();
    expect(segments()).toEqual(['24 h', '3 days', 'Week', 'Month', 'All']);
    for (const control of ['void-button[data-action="open-board"]', 'void-button[data-action="refresh"]', 'void-input[data-filter="q"]', 'void-button[data-action="filters"]']) expect(q(control)!.getAttribute('size')).toBe('lg');
    expect(q('void-table, [data-action="add-due-date"]')).toBeNull();
    expect(Array.from(el.querySelectorAll('h2')).map((h) => h.textContent)).toEqual(['Overdue1', 'No due date1']);
    expect(q('li[data-item="wi_1"] [data-void-type="caption"]')!.textContent).toBe('Ops, Open, Yesterday');
    expect(q('li[data-item="wi_2"] [data-void-type="caption"]')!.textContent).toBe('Ops, Open');
    expect(calls.some((c) => c.url.startsWith('/v1/items/'))).toBe(false);
    click(q('li[data-item="wi_2"] svg'));
    expect(navs.at(-1)).toEqual({ change: { drawerItemId: 'wi_2' }, history: 'push' });
  });
});

describe('assignee filter', () => {
  it('groups principals into Humans and Agents and submits the principal', async () => {
    routes();
    mount();
    await tick();
    const box = q('void-combobox[data-filter="assignee"]')!;
    const options = Array.from(box.querySelectorAll('void-option'));
    expect(options.slice(0, 3).map((o) => o.textContent)).toEqual(['Any assignee', 'Me', 'Unassigned']);
    expect(Array.from(box.querySelectorAll('void-option-group-label')).map((g) => g.textContent)).toEqual(['Humans', 'Agents']);
    expect(box.querySelector('[data-group="humans"] void-option')!.textContent).toBe('Kaz Walker (@kaz)');
    expect(box.querySelector('[data-group="agents"] void-option')!.getAttribute('value')).toBe('agt_dev');
    expect(q('[data-assignee-fallback]')).toBeNull();
    input(box, 'agt_dev');
    expect(navs.at(-1)!.change.filters).toEqual({ assignee: 'agt_dev' });
    input(box, 'any');
    expect(navs.at(-1)!.change.filters).toEqual({});
  });

  it('falls back to a username field without a directory', async () => {
    routes({ directory: { principals: [], available: false } });
    mount({ mode: 'all' });
    await tick();
    const select = q('select[data-filter="assignee"]')!;
    expect(select.querySelectorAll('optgroup')).toHaveLength(0);
    const fallback = q('void-input[data-assignee-fallback]')!;
    fallback.dispatchEvent(new CustomEvent('void-change', { detail: { value: ' kaz ' } }));
    flush();
    expect(navs.at(-1)!.change.filters).toEqual({ assignee: 'kaz' });
    // Rows show the raw assignee.
    expect(q('[data-assignee]')!.textContent).toBe('sub-kaz');
  });
});

describe('quick view', () => {
  const view = () => q('void-dialog[data-quick-view]')!;

  it('opens from a row click and closes through the queue', async () => {
    routes();
    mount();
    await tick();
    expect(view().hasAttribute('open')).toBe(false);
    click(q('tr[data-item="wi_1"] td:nth-child(3)'));
    expect(navs.at(-1)).toEqual({ change: { drawerItemId: 'wi_1' }, history: 'push' });
    await tick();
    expect(view().hasAttribute('open')).toBe(true);
    view().dispatchEvent(new CustomEvent('void-close', { detail: { reason: 'escape' }, cancelable: true }));
    flush();
    expect(navs.at(-1)).toEqual({ change: { drawerItemId: null }, history: 'push' });
  });

  it('refreshes the queue and counts after a move', async () => {
    const calls = routes();
    mount({ drawer: 'wi_1' });
    await tick();
    const before = searches(calls).length;
    click(view().querySelector('void-button[data-transition-key="complete"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/items/wi_1/transition')!.body).toEqual({ transition_id: 'trn_ha_complete' });
    expect(summaryRefreshes).toBe(1);
    expect(searches(calls).length).toBe(before + 1);
    expect(view().querySelector('[data-testid="quick-view-step"]')!.textContent).toBe('Done');
  });
});

describe('ActionQueue: blocked items', () => {
  const atBlocked = (id: string, over: Record<string, unknown> = {}) =>
    entry({ id, title: `Ask ${id}`, current_step_id: 'stp_ha_blocked', status: 'Blocked', tone: 'danger', action_kind: undefined, due_at: undefined, ...over });

  it('counts them in a quiet row, which lists them with what they wait for', async () => {
    const back = atBlocked('wi_7', { action_kind: 'assigned', due_at: '2026-12-01T09:00:00Z' });
    const calls = routes({ blocked: [back, atBlocked('wi_8', { due_at: '2099-01-11' }), atBlocked('wi_9')], reasons: { wi_8: 'The webhook URL' } });
    mount({ filters: { project_id: 'prj_ops', due_within: '24h', priority: 'high' } });
    await tick();
    const row = q('[data-action="toggle-blocked"]')!;
    expect(row.textContent!.replace(/\s+/g, ' ').trim()).toBe('Blocked 2');
    expect(row.getAttribute('aria-expanded')).toBe('false');
    expect(q('[data-blocked] li')).toBeNull();
    const asked = calls.find((c) => params(c).step_id === 'stp_ha_blocked')!;
    expect(params(asked)).toEqual({ assignee: 'me', step_id: 'stp_ha_blocked', state: 'open', sort: 'due_asc', limit: '200', project_id: 'prj_ops', priority: 'high' });
    // Nobody asked for the reasons yet.
    expect(calls.some((c) => c.url.endsWith('/history'))).toBe(false);

    click(row);
    await tick();
    expect(q('[data-action="toggle-blocked"]')!.getAttribute('aria-expanded')).toBe('true');
    expect([...el.querySelectorAll('[data-blocked] li')].map((li) => li.getAttribute('data-item'))).toEqual(['wi_8', 'wi_9']);
    // The heading says "Blocked" for all of them, but no day.
    const lines = (id: string) => [...el.querySelectorAll(`[data-blocked] [data-item="${id}"] [data-void-type="caption"]`)].map((l) => l.textContent!.trim());
    expect(lines('wi_8')).toEqual([expect.stringMatching(/^[^,]+, Jan 11, 2099$/), 'The webhook URL']);
    // No due date, and a history that can't be read.
    expect(lines('wi_9')).toEqual([expect.stringMatching(/^[^,]+$/)]);
    click(q('[data-blocked] [data-item="wi_8"] a'));
    await tick();
    expect(navs.at(-1)!.change.drawerItemId).toBe('wi_8');
  });

  it('counts past the listed ones, below an empty queue too', async () => {
    routes({ items: [], blocked: [atBlocked('wi_8')], blockedTotal: 412 });
    mount();
    await tick();
    expect(q('[data-empty]')).not.toBeNull();
    expect(q('[data-action="toggle-blocked"]')!.textContent).toContain('412');
  });

  it('has no row without any, in All Issues, or for filters that leave none', async () => {
    routes({ blocked: [atBlocked('wi_7', { action_kind: 'assigned' })] });
    mount();
    await tick();
    expect(q('[data-blocked]')).toBeNull();
    dispose?.();
    el.remove();

    for (const init of [{ mode: 'all' as const }, { filters: { assignee: 'agt_dev' } }, { filters: { action_kind: 'approval' } }]) {
      const calls = routes({ blocked: [atBlocked('wi_8')] });
      mount(init);
      await tick();
      expect(q('[data-blocked]')).toBeNull();
      expect(calls.some((c) => params(c).step_id === 'stp_ha_blocked')).toBe(false);
      dispose?.();
      el.remove();
    }
  });

  it.each(['needs', 'all'] as const)('says what one in the list waits for, and "Blocked" only as its step (%s)', async (mode) => {
    routes({ items: [entry(), atBlocked('wi_7', { action_kind: 'assigned', due_at: '2026-12-01T09:00:00Z' })], reasons: { wi_7: 'The webhook URL' } });
    mount({ mode });
    await tick();
    expect(q('[data-item="wi_7"] td:first-child [data-blocked-note]')!.textContent).toBe('The webhook URL');
    expect(q('[data-item="wi_7"]')!.textContent!.match(/Blocked/g)).toHaveLength(1);
    expect(q('[data-item="wi_1"] [data-blocked-note]')).toBeNull();
    expect(q('[data-item="wi_7"] [data-action="quick-complete"]')).toBeNull();
  });
});
