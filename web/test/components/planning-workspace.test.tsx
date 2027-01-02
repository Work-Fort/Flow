// SPDX-License-Identifier: Apache-2.0
// Backlog stack, kanban active-milestone scope and quick-create planning.
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Workspace } from '../../src/components/workspace';
import { resetUIPreferences } from '../../src/stores/preferences';
import { check, click, input, instance, mockFetch, planningItems, planningMilestones, planningTemplate, tick } from '../helpers';

function routes(opts: { view?: string; milestones?: unknown[]; items?: ReturnType<typeof planningItems> } = {}) {
  const items = opts.items ?? planningItems();
  const milestones = opts.milestones ?? planningMilestones;
  return mockFetch((c) => {
    if (c.url === '/v1/instances' && c.method === 'GET') {
      return { body: [{ ...instance, ui_config: opts.view ? { default_view: opts.view, table_columns: ['step'] } : null }] };
    }
    if (c.url === '/v1/templates/tpl_1') return { body: planningTemplate };
    if (c.url === '/v1/instances/ins_1/items?include_icebox=true') return { body: items };
    if (c.url.startsWith('/v1/milestones?')) {
      const q = new URLSearchParams(c.url.split('?')[1]);
      return { body: milestones.filter((m) => (m as { scope_type: string }).scope_type === q.get('scope_type')) };
    }
    if (c.url.startsWith('/v1/items/') && c.method === 'PATCH') {
      const it = items.find((i) => i.id === c.url.slice('/v1/items/'.length))!;
      return { body: { ...it, ...(c.body as object) } };
    }
    if (c.url === '/v1/instances/ins_1/items' && c.method === 'POST') return { status: 201, body: { ...items[0], id: 'wi_new' } };
    return undefined;
  });
}

async function mount(view?: string, opts: Parameters<typeof routes>[0] = {}) {
  const calls = routes({ view, ...opts });
  const el = document.createElement('div');
  render(() => <Workspace projectId="prj_1" onOpenItem={() => {}} />, el);
  await tick();
  return { el, calls };
}

const sectionIds = (el: Element) => Array.from(el.querySelectorAll('[data-section]')).map((s) => s.getAttribute('data-section'));
const rowIds = (el: Element, section: string) =>
  Array.from(el.querySelectorAll(`[data-section="${section}"] tr[data-row]`)).map((r) => r.getAttribute('data-row'));

afterEach(() => {
  vi.unstubAllGlobals();
  resetUIPreferences();
});

describe('Backlog / list stack', () => {
  it('stacks ranked active milestones above the cutline, then planned, unassigned and a collapsed icebox', async () => {
    const { el } = await mount('list');
    expect(sectionIds(el)).toEqual(['ms_a1', 'ms_a2', 'cutline', 'ms_p1', 'unassigned', 'icebox']);
    const badges = Array.from(el.querySelectorAll('[data-section="ms_a1"] [data-section-badge], [data-section="ms_a2"] [data-section-badge]')).map((b) => b.textContent);
    expect(badges).toEqual(['#1', '#2']);
    expect(el.querySelector('void-divider[data-section="cutline"]')!.getAttribute('label')).toContain('Active cutline');
    expect(rowIds(el, 'ms_a1')).toEqual(['wi_a1', 'wi_a1b']);
    expect(rowIds(el, 'unassigned')).toEqual(['wi_u1']);
    // Icebox is collapsed by default, with its count visible.
    expect(rowIds(el, 'icebox')).toEqual([]);
    expect(el.querySelector('[data-section="icebox"] [data-section-count]')!.textContent).toBe('1');
    click(el.querySelector('[data-section="icebox"] [data-section-toggle]'));
    expect(rowIds(el, 'icebox')).toEqual(['wi_i1']);
  });

  it('marks started items below the cutline', async () => {
    const { el } = await mount('list');
    const cue = (id: string) => el.querySelector(`tr[data-row="${id}"] [data-cue="below-cutline"]`);
    expect(cue('wi_p1')).not.toBeNull();
    expect(cue('wi_a1')).toBeNull();
    expect(cue('wi_u1')).toBeNull();
  });

  it('reorders, moves, promotes and iceboxes inline', async () => {
    const { el, calls } = await mount('list');
    const patches = () => calls.filter((c) => c.method === 'PATCH');

    click(el.querySelector('[data-plan="wi_a1b"] [data-action="rank-up"]'));
    await tick();
    expect(patches()[0]).toMatchObject({ url: '/v1/items/wi_a1b', body: { before_item_id: 'wi_a1' } });
    expect(el.querySelector('[data-plan="wi_a1"] [data-action="rank-up"]')!.hasAttribute('disabled')).toBe(true);

    expect(el.querySelector('[data-plan] select')).toBeNull();
    click(el.querySelector('[data-plan="wi_u1"] [data-action="change-milestone"]'));
    input(el.querySelector('[data-plan="wi_u1"] select') as HTMLSelectElement, 'ms_p1');
    await tick();
    expect(patches()[1]).toMatchObject({ url: '/v1/items/wi_u1', body: { milestone_id: 'ms_p1', bucket: 'backlog' } });

    click(el.querySelector('[data-plan="wi_p1"] [data-action="promote"]'));
    await tick();
    expect(patches()[2]).toMatchObject({ url: '/v1/items/wi_p1', body: { milestone_id: 'ms_a1', before_item_id: 'wi_a1' } });

    click(el.querySelector('[data-plan="wi_u1"] [data-action="icebox"]'));
    await tick();
    expect(patches()[3]).toMatchObject({ url: '/v1/items/wi_u1', body: { bucket: 'icebox' } });

    click(el.querySelector('[data-section="icebox"] [data-section-toggle]'));
    click(el.querySelector('[data-plan="wi_i1"] [data-action="unicebox"]'));
    await tick();
    expect(patches()[4]).toMatchObject({ url: '/v1/items/wi_i1', body: { bucket: 'backlog' } });
    // Items already in #1 cannot be promoted.
    expect(el.querySelector('[data-plan="wi_a1"] [data-action="promote"]')).toBeNull();
  });

  it('surfaces placement errors', async () => {
    const { el } = await mount('list');
    vi.unstubAllGlobals();
    mockFetch((c) => (c.method === 'PATCH' ? { status: 422, body: { detail: 'milestone does not accept this item' } } : { body: [] }));
    click(el.querySelector('[data-plan="wi_u1"] [data-action="icebox"]'));
    await tick();
    expect(el.querySelector('[data-testid="plan-error"]')!.textContent).toContain('milestone does not accept this item');
  });
});

describe('Kanban active milestones', () => {
  const cards = (el: Element) => Array.from(el.querySelectorAll('[data-item]')).map((c) => c.getAttribute('data-item'));

  it('defaults to active milestone items and filters by one milestone or shows all', async () => {
    const { el, calls } = await mount();
    const select = () => el.querySelector('select[data-filter="milestone"]') as HTMLSelectElement;
    const trigger = () => el.querySelector('[data-action="filters"]')!.textContent;
    expect(cards(el).sort()).toEqual(['wi_a1', 'wi_a1b', 'wi_a2']);
    expect(Array.from(select().options).map((o) => o.textContent)).toEqual(['Active milestones', '#1 GA', '#2 Polish', 'All']);
    expect(trigger()).toBe('Filters');

    input(select(), 'ms_a2');
    expect(cards(el)).toEqual(['wi_a2']);
    expect(trigger()).toBe('Filters (1)');
    click(el.querySelector('[data-action="clear-filters"]'));
    expect(cards(el)).toHaveLength(3);

    input(select(), 'all');
    expect(cards(el)).toHaveLength(6);
    expect(el.querySelector('[data-item="wi_p1"] [data-cue="below-cutline"]')).not.toBeNull();
    expect(el.querySelector('[data-item="wi_i1"] [data-cue="icebox"]')).not.toBeNull();
    await tick();
    expect(calls.filter((c) => c.url === '/v1/me/preferences' && c.method === 'PATCH').map((c) => c.body)).toEqual([
      { preferences: { workspace_scopes: { ins_1: 'all' } } },
    ]);
  });

  it('falls back to every item when the instance has no active milestones', async () => {
    const { el } = await mount(undefined, { milestones: planningMilestones.filter((m) => m.status !== 'active') });
    expect(el.querySelector('select[data-filter="milestone"]')).toBeNull();
    expect(cards(el)).toHaveLength(6);
  });
});

describe('Quick create planning controls', () => {
  it('creates an item in a milestone at the top of its group', async () => {
    const { el, calls } = await mount('list');
    click(el.querySelector('void-button[data-action="new-item"]'));
    input(el.querySelector('void-input[name="title"]'), 'New work');
    const options = Array.from(el.querySelectorAll('select[name="milestone_id"] option')).map((o) => o.textContent);
    expect(options).toEqual(['Unassigned', '#1 GA · project', '#2 Polish · org', 'Next (planned) · project']);
    input(el.querySelector('select[name="milestone_id"]') as HTMLSelectElement, 'ms_a1');
    input(el.querySelector('select[name="placement"]') as HTMLSelectElement, 'top');
    click(el.querySelector('void-button[data-action="create-item"]'));
    await tick();
    expect(calls.find((c) => c.method === 'POST')!.body).toMatchObject({ title: 'New work', milestone_id: 'ms_a1', before_item_id: 'wi_a1' });
  });

  it('creates an iceboxed item without a milestone', async () => {
    const { el, calls } = await mount('list');
    click(el.querySelector('void-button[data-action="new-item"]'));
    input(el.querySelector('void-input[name="title"]'), 'Parked');
    input(el.querySelector('select[name="milestone_id"]') as HTMLSelectElement, 'ms_a1');
    check(el.querySelector('void-checkbox[name="icebox"]'));
    await tick(0);
    expect((el.querySelector('select[name="milestone_id"]') as HTMLSelectElement).disabled).toBe(true);
    click(el.querySelector('void-button[data-action="create-item"]'));
    await tick();
    const body = calls.find((c) => c.method === 'POST')!.body as Record<string, unknown>;
    expect(body).toMatchObject({ title: 'Parked', bucket: 'icebox' });
    expect(body.milestone_id).toBeUndefined();
  });
});
