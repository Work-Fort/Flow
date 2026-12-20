// SPDX-License-Identifier: Apache-2.0
// WorkItemDetail planning controls and the icebox start guard.
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { WorkItemDetail } from '../../src/components/work-item-detail';
import { click, input, instance, mockFetch, planningMilestones, planningTemplate, tick, workItem } from '../helpers';

function routes(item: ReturnType<typeof workItem>, group: ReturnType<typeof workItem>[] = []) {
  let current: Record<string, unknown> = item;
  return mockFetch((c) => {
    if (c.url === '/v1/items/wi_1' && c.method === 'GET') return { body: current };
    if (c.url === '/v1/items/wi_1' && c.method === 'PATCH') {
      current = { ...current, ...(c.body as object), updated_at: '2026-01-03T00:00:00Z' };
      if ((c.body as { bucket?: string }).bucket === 'icebox') delete current.milestone_id;
      return { body: current };
    }
    if (c.url === '/v1/instances/ins_1') return { body: instance };
    if (c.url === '/v1/templates/tpl_1') return { body: planningTemplate };
    if (c.url === '/v1/items/wi_1/history' || c.url === '/v1/items/wi_1/links') return { body: [] };
    if (c.url.startsWith('/v1/milestones?')) {
      const q = new URLSearchParams(c.url.split('?')[1]);
      return { body: planningMilestones.filter((m) => m.scope_type === q.get('scope_type')) };
    }
    if (c.url.startsWith('/v1/instances/ins_1/items?')) return { body: group };
    return undefined;
  });
}

async function mount(item: ReturnType<typeof workItem>, group?: ReturnType<typeof workItem>[]) {
  const calls = routes(item, group);
  const el = document.createElement('div');
  render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
  await tick();
  return { el, calls };
}

afterEach(() => vi.unstubAllGlobals());

describe('WorkItemDetail planning', () => {
  it('guards starting an icebox item and un-iceboxes in one click', async () => {
    const { el, calls } = await mount(workItem({ bucket: 'icebox' }));
    const start = el.querySelector('void-button[data-transition="trn_start"]')!;
    expect(start.hasAttribute('disabled')).toBe(true);
    expect(el.querySelector('[data-testid="icebox-guard"]')).not.toBeNull();
    expect(el.querySelector('[data-cue="icebox"]')).not.toBeNull();
    click(el.querySelector('void-button[data-action="plan"]'));
    expect((el.querySelector('select[name="milestone_id"]') as HTMLSelectElement).disabled).toBe(true);

    click(el.querySelector('void-button[data-action="guard-unicebox"]'));
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ bucket: 'backlog' });
    expect(el.querySelector('[data-testid="icebox-guard"]')).toBeNull();
    expect(el.querySelector('void-button[data-transition="trn_start"]')!.hasAttribute('disabled')).toBe(false);
  });

  it('offers scope-filtered open milestones and moves the item', async () => {
    const { el, calls } = await mount(workItem({ bucket: 'backlog', milestone_id: 'ms_a1' }));
    // Reading: values as text; the controls open from Plan.
    expect(el.querySelector('[data-testid="summary"]')!.textContent).toContain('#1 GA');
    expect(el.querySelector('select[name="milestone_id"], [data-action="icebox"], [data-action="rank-top"]')).toBeNull();
    click(el.querySelector('void-button[data-action="plan"]'));
    const opts = Array.from(el.querySelectorAll('select[name="milestone_id"] option')).map((o) => o.textContent);
    expect(opts).toEqual(['Unassigned', '#1 GA · project', '#2 Polish · org', 'Next (planned) · project']);
    expect(el.querySelector('[data-testid="horizon"]')!.textContent).toBe('active');
    input(el.querySelector('select[name="milestone_id"]') as HTMLSelectElement, 'ms_p1');
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ milestone_id: 'ms_p1', bucket: 'backlog' });

    click(el.querySelector('void-button[data-action="icebox"]'));
    await tick();
    expect(calls.filter((c) => c.method === 'PATCH')[1].body).toEqual({ bucket: 'icebox' });
  });

  it('shows the below-cutline cue on started work outside active milestones', async () => {
    const { el } = await mount(workItem({ bucket: 'backlog', milestone_id: 'ms_p1', current_step_id: 'stp_doing' }));
    expect(el.querySelector('[data-cue="below-cutline"]')).not.toBeNull();
  });

  it('moves the item to the top of its group', async () => {
    const group = [workItem({ id: 'wi_x', rank: 10 }), workItem({ id: 'wi_1', rank: 20 }), workItem({ id: 'wi_y', rank: 30 })];
    const { el, calls } = await mount(workItem({ bucket: 'backlog', milestone_id: 'ms_a1', rank: 20 }), group);
    click(el.querySelector('void-button[data-action="plan"]'));
    click(el.querySelector('void-button[data-action="rank-top"]'));
    await tick();
    expect(calls.some((c) => c.url === '/v1/instances/ins_1/items?milestone_id=ms_a1')).toBe(true);
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ before_item_id: 'wi_x' });
    click(el.querySelector('void-button[data-action="rank-bottom"]'));
    await tick();
    expect(calls.filter((c) => c.method === 'PATCH')[1].body).toEqual({ after_item_id: 'wi_y' });
  });
});
