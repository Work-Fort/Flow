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
    { id: 'stp_ha_done', template_id: HA, key: 'done', name: 'Done', type: 'task', position: 1 },
    { id: 'stp_ha_declined', template_id: HA, key: 'declined', name: 'Declined', type: 'task', position: 2 },
  ],
  transitions: [
    { id: 'trn_ha_complete', template_id: HA, key: 'complete', name: 'Complete', from_step_id: 'stp_ha_open', to_step_id: 'stp_ha_done' },
    { id: 'trn_ha_decline', template_id: HA, key: 'decline', name: 'Decline', from_step_id: 'stp_ha_open', to_step_id: 'stp_ha_declined' },
  ],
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
}

let summaryCount = 3;

function routes(opts: Opts = {}) {
  let item = opts.item ?? fullItem();
  let items = opts.items ?? [entry()];
  return mockFetch((c) => {
    const [path] = c.url.split('?');
    if (path === '/v1/principals') return { body: opts.directory ?? { principals, available: true } };
    if (path === '/v1/projects') return { body: [{ id: 'prj_ops', name: 'Ops' }, { id: 'prj_flow', name: 'Flow' }] };
    if (path === '/v1/instances') return { body: instances };
    if (path === '/v1/templates') return { body: [humanAction, gated] };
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
      summaryCount = 2;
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
    const [mode, setMode] = createSignal<QueueMode>(init.mode ?? 'needs');
    const [filters, setFilters] = createSignal<QueueFilters>(init.filters ?? {});
    const [drawer, setDrawer] = createSignal<string | null>(init.drawer ?? null);
    return (
      <ActionQueue
        mode={mode()}
        filters={filters()}
        drawerItemId={drawer()}
        summary={{ assigned_count: 2, approval_count: 1, total_count: summaryCount }}
        onNavigate={(change, history) => {
          navs.push({ change, history });
          if (change.mode) setMode(change.mode);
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
const searches = (calls: Call[]) => calls.filter((c) => c.url.startsWith('/v1/items?') || c.url === '/v1/items');
function params(c: Call): Record<string, string> {
  const out: Record<string, string> = {};
  new URLSearchParams(c.url.split('?')[1] ?? '').forEach((v, k) => (out[k] = v));
  return out;
}

beforeEach(() => {
  summaryCount = 3;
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

  it('lists the caller\'s items with resolved names, badges and counts', async () => {
    const calls = routes();
    mount();
    await tick();
    expect(params(searches(calls)[0])).toEqual({ needs_my_action: 'true', limit: '25' });
    expect(q('h1')!.textContent).toBe('Action Queue');
    expect(q('select[data-queue-mode] option[value="needs"]')!.textContent).toBe('Needs my action (3)');
    expect(crowdedRows(el)).toEqual([]);
    const table = q('void-table')!;
    for (const a of ['compact', 'hoverable', 'sticky-header', 'manual']) expect(table.hasAttribute(a)).toBe(true);
    const row = q('tr[data-item="wi_1"]')!;
    expect(row.querySelector('[data-id-pill] [data-item-id]')!.textContent).toBe('wi_1');
    expect(row.querySelector('[data-assignee]')!.textContent).toBe('Kaz Walker');
    expect(row.querySelector('[data-action-kind="assigned"]')!.textContent).toBe('Assigned');
    expect(row.textContent).toContain('Ops');
    expect(row.textContent).toContain('ops-tasks');
    expect(row.querySelector('a[data-action="open-item"]')!.getAttribute('href')).toBe('/flow/work-items/wi_1?project_id=prj_ops');
    expect(q('[data-total]')!.textContent).toBe('1 to 1 of 1');
  });

  it('copies the ID of a row in one click, without opening the row', async () => {
    const copied = stubClipboard();
    routes({ items: [entry({ id: 'wi_3a91c0de' })] });
    mount();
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
    expect(q('void-drawer[data-drawer="action"]')!.hasAttribute('open')).toBe(false);
  });

  it('shows the approval badge and an empty state', async () => {
    routes({ items: [entry({ action_kind: 'approval', step_type: 'gate', status: 'Review' })] });
    mount();
    await tick();
    expect(q('[data-action-kind="approval"]')!.textContent).toBe('Awaiting Approval');
    dispose!();
    el.remove();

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
    expect(badges('wi_1')).toEqual(['Awaiting Approval', 'high']);
    expect(badges('wi_2')).toEqual(['high']);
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
      ['low', 'SPAN', null],
      ['normal', 'SPAN', null],
      ['high', 'VOID-BADGE', 'warning'],
      ['critical', 'VOID-BADGE', 'error'],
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
    const stack = q('void-toolbar')!.parentElement!;
    expect([stack.tagName, stack.getAttribute('gap')]).toEqual(['VOID-STACK', 'stack']);
    expect(stack.contains(q('void-table'))).toBe(true);
  });

  it('shows the tags of each item in both modes', async () => {
    for (const mode of ['needs', 'all'] as const) {
      routes({ items: [entry({ tags: ['docs', 'ga'] }), entry({ id: 'wi_2' })] });
      mount({ mode });
      await tick();
      const tags = (id: string) => Array.from(el.querySelectorAll(`tr[data-item="${id}"] void-tag`)).map((t) => t.textContent);
      expect(tags('wi_1')).toEqual(['docs', 'ga']);
      expect(tags('wi_2')).toEqual([]);
      if (mode === 'needs') {
        dispose!();
        el.remove();
      }
    }
  });

  it('searches every issue in All Issues mode and switches mode', async () => {
    const calls = routes();
    mount({ mode: 'all', filters: { action_kind: 'approval' } });
    await tick();
    expect(q('h1')!.textContent).toBe('All Issues');
    expect(params(searches(calls)[0])).toEqual({ state: 'open', limit: '25' });
    expect(q('[data-filter="action_kind"]')).toBeNull();
    input(q('select[data-queue-mode]'), 'needs');
    expect(navs.at(-1)).toEqual({ change: { mode: 'needs', filters: { action_kind: 'approval' }, drawerItemId: null }, history: 'push' });
    await tick();
    expect(params(searches(calls).at(-1)!)).toEqual({ action_kind: 'approval', needs_my_action: 'true', limit: '25' });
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
    input(q('select[data-filter="sort"]'), 'due_asc');
    await tick();
    expect(params(searches(calls).at(-1)!)).toEqual({
      project_id: 'prj_flow',
      priority: 'critical',
      action_kind: 'approval',
      sort: 'due_asc',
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
    expect(navs.at(-1)!.change).toEqual({ mode: 'all', filters: {}, drawerItemId: null });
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
    expect(chips.map((c) => c.textContent)).toEqual(['Search: key', 'Assignee: Flow Dev', 'Priority: high']);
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
    mount();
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

describe('action drawer', () => {
  const drawer = () => q('void-drawer[data-drawer="action"]')!;
  const inDrawer = (sel: string) => drawer().querySelector(sel) as HTMLElement | null;

  it('opens from a row click and closes through the queue', async () => {
    routes();
    mount();
    await tick();
    expect(drawer().hasAttribute('open')).toBe(false);
    click(q('tr[data-item="wi_1"] td:nth-child(3)'));
    expect(navs.at(-1)).toEqual({ change: { drawerItemId: 'wi_1' }, history: 'push' });
    await tick();
    expect(drawer().hasAttribute('open')).toBe(true);
    expect(drawer().getAttribute('side')).toBe('right');
    expect(drawer().getAttribute('size')).toBe('lg');
    drawer().dispatchEvent(new CustomEvent('void-close', { detail: { reason: 'escape' }, cancelable: true }));
    flush();
    expect(navs.at(-1)).toEqual({ change: { drawerItemId: null }, history: 'push' });
  });

  it('shows the item, its safe links, fields and reserved sections', async () => {
    routes();
    mount({ drawer: 'wi_1' });
    await tick();
    expect(inDrawer('void-drawer-title')!.textContent).toBe('Rotate the key');
    expect(inDrawer('void-drawer-description [data-item-id]')!.textContent).toBe('wi_1');
    expect(inDrawer('void-drawer-description')!.textContent).toContain(' · Ops · ops-tasks');
    expect(inDrawer('[data-testid="drawer-step"]')!.textContent).toBe('Open');
    expect(inDrawer('[data-field="requester"]')!.textContent).toBe('Flow Dev');
    expect(inDrawer('[data-field="instructions"]')!.textContent).toBe('Use the vault CLI.');
    expect(inDrawer('[data-field="description"]')!.textContent).toBe('Rotate the staging key.');
    const links = Array.from(drawer().querySelectorAll('a[data-action-url]'));
    expect(links.map((a) => a.getAttribute('href'))).toEqual(['https://example.com/runbook']);
    expect(links[0].getAttribute('rel')).toBe('noopener noreferrer');
    expect(inDrawer('[data-drawer-section="fields"]')!.textContent).toContain('OPS-7');
    expect(inDrawer('[data-drawer-section="attachments"]')).not.toBeNull();
    expect(inDrawer('[data-drawer-section="comments"]')).not.toBeNull();
    expect(inDrawer('a[data-action="open-detail"]')!.getAttribute('href')).toBe('/flow/work-items/wi_1?project_id=prj_ops');
    click(inDrawer('a[data-action="open-detail"]'));
    expect(opened).toEqual(['wi_1']);
  });

  it('completes with a response and note, then refreshes the queue and counts', async () => {
    const calls = routes();
    mount({ drawer: 'wi_1' });
    await tick();
    const buttons = Array.from(drawer().querySelectorAll('void-button[data-transition]')).map((b) => b.textContent);
    expect(buttons).toEqual(['Complete', 'Decline']);
    expect(inDrawer('void-button[data-transition-key="decline"]')!.getAttribute('color')).toBe('error');
    input(inDrawer('void-textarea[name="response"]'), 'Rotated at 10:00');
    input(inDrawer('void-input[name="reason"]'), 'done');
    const before = searches(calls).length;
    click(inDrawer('void-button[data-transition-key="complete"]'));
    await tick();
    const patch = calls.find((c) => c.method === 'PATCH' && c.url === '/v1/items/wi_1')!;
    expect(patch.body).toEqual({ fields_patch: { response: 'Rotated at 10:00' }, expected_updated_at: '2026-12-18T10:00:00Z' });
    expect(calls.find((c) => c.url === '/v1/items/wi_1/transition')!.body).toEqual({ transition_id: 'trn_ha_complete', reason: 'done' });
    expect(summaryRefreshes).toBe(1);
    expect(searches(calls).length).toBe(before + 1);
    // The drawer stays on the item, now done, with the response saved.
    await tick();
    expect(inDrawer('[data-testid="drawer-step"]')!.textContent).toBe('Done');
    expect(inDrawer('[data-field="response"]')!.textContent).toBe('Rotated at 10:00');
    expect(drawer().querySelectorAll('void-button[data-transition]')).toHaveLength(0);
  });

  it('declines without a response', async () => {
    const calls = routes();
    mount({ drawer: 'wi_1' });
    await tick();
    click(inDrawer('void-button[data-transition-key="decline"]'));
    await tick();
    expect(calls.some((c) => c.method === 'PATCH')).toBe(false);
    expect(calls.find((c) => c.url === '/v1/items/wi_1/transition')!.body).toEqual({ transition_id: 'trn_ha_decline' });
    expect(summaryRefreshes).toBe(1);
  });

  it('approves and rejects a gate', async () => {
    const gateItem = fullItem({ instance_id: 'ins_dev', current_step_id: 'stp_review', fields: {} });
    let calls = routes({ item: gateItem, items: [entry({ instance_id: 'ins_dev', action_kind: 'approval', step_type: 'gate' })] });
    mount({ drawer: 'wi_1' });
    await tick();
    expect(drawer().querySelectorAll('void-button[data-transition]')).toHaveLength(0);
    expect(inDrawer('[data-testid="drawer-action-kind"]')!.textContent).toBe('Awaiting Approval');
    input(inDrawer('void-textarea[name="response"]'), 'LGTM');
    input(inDrawer('void-input[name="reason"]'), 'ship it');
    click(inDrawer('void-button[data-action="approve"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/items/wi_1/approve')!.body).toEqual({ comment: 'ship it', fields_patch: { response: 'LGTM' } });
    expect(summaryRefreshes).toBe(1);
    dispose!();
    el.remove();

    calls = routes({ item: gateItem });
    mount({ drawer: 'wi_1' });
    await tick();
    input(inDrawer('void-input[name="reason"]'), 'needs tests');
    click(inDrawer('void-button[data-action="reject"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/items/wi_1/reject')!.body).toEqual({ comment: 'needs tests' });
    expect(summaryRefreshes).toBe(1);
  });

  it('shows what a gate approves, sends its digest, and asks again when it changed', async () => {
    const gateItem = fullItem({ instance_id: 'ins_dev', current_step_id: 'stp_review', fields: {} });
    const calls = routes({ item: gateItem });
    let digest = 'a'.repeat(64);
    const inner = globalThis.fetch;
    vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
      const answer = (status: number, body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status }));
      if (url.endsWith('/v1/items/wi_1/gate')) {
        return answer(200, { can_approve: true, subject: { kind: 'release', ref: 'c'.repeat(40), digest, details: [{ key: 'app', label: 'App', value: 'docs' }] } });
      }
      if (url.endsWith('/approve') && JSON.parse(String(init?.body)).subject_digest !== digest) {
        calls.push({ method: 'POST', url, body: JSON.parse(String(init?.body)) });
        return answer(409, { detail: 'another subject' });
      }
      return inner(url, init);
    });
    const approvals = () => calls.filter((c) => c.url === '/v1/items/wi_1/approve').map((c) => c.body);
    mount({ drawer: 'wi_1' });
    await tick(60);
    expect(inDrawer('[data-subject-detail="app"]')!.textContent).toBe('docs');
    expect(inDrawer('[data-subject="digest"]')!.textContent).toBe(digest);

    const old = digest;
    digest = 'b'.repeat(64);
    input(inDrawer('void-input[name="reason"]'), 'ship it');
    click(inDrawer('void-button[data-action="approve"]'));
    await tick(60);
    expect(approvals()).toEqual([{ comment: 'ship it', subject_digest: old }]);
    expect(inDrawer('[data-testid="gate-subject-changed"]')).not.toBeNull();
    expect(inDrawer('[data-subject="digest"]')!.textContent).toBe(digest);

    click(inDrawer('void-button[data-action="approve"]'));
    await tick(60);
    expect(approvals()[1]).toEqual({ comment: 'ship it', subject_digest: digest });
    expect(inDrawer('[data-testid="gate-subject"]')).toBeNull();
  });

  it('reassigns through the principal picker', async () => {
    const calls = routes();
    mount({ drawer: 'wi_1' });
    await tick();
    const picker = inDrawer('void-combobox[data-assignee-picker]')!;
    expect(picker.getAttribute('value')).toBe('sub-kaz');
    expect(Array.from(picker.querySelectorAll('void-option-group-label')).map((l) => l.textContent)).toEqual(['Humans', 'Agents']);
    picker.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'agt_dev' } }));
    flush();
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ assigned_agent_id: 'agt_dev', expected_updated_at: '2026-12-18T10:00:00Z' });
    expect(summaryRefreshes).toBe(1);
  });

  it('shows a failed action in the drawer', async () => {
    mockFetch((c) => {
      const [path] = c.url.split('?');
      if (path === '/v1/items/wi_1/transition') return { status: 409, body: { detail: 'item moved on' } };
      if (path === '/v1/items/wi_1') return { body: fullItem() };
      if (path === '/v1/instances/ins_ha') return { body: instances[0] };
      if (path === `/v1/templates/${HA}`) return { body: humanAction };
      if (path === '/v1/items') return { body: { items: [entry()], total: 1 } };
      if (path === '/v1/principals') return { body: { principals, available: true } };
      return { body: [] };
    });
    mount({ drawer: 'wi_1' });
    await tick();
    click(inDrawer('void-button[data-transition-key="complete"]'));
    await tick();
    expect(inDrawer('void-banner[color="error"]')!.textContent).toContain('item moved on');
    expect(summaryRefreshes).toBe(0);
  });
});
