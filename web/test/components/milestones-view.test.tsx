// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { MilestonesView } from '../../src/components/milestones-view';
import { click, input, instance, milestone, mockFetch, planningTemplate, tick, workItem } from '../helpers';

const projectMilestones = [
  milestone({ id: 'ms_a1', key: 'ga', name: 'GA', position: 1, target_date: '2027-01-15T00:00:00Z' }),
  milestone({ id: 'ms_a2', key: 'polish', name: 'Polish', position: 2 }),
  milestone({ id: 'ms_p1', key: 'next', name: 'Next', status: 'planned', position: 1 }),
  milestone({ id: 'ms_c1', key: 'alpha', name: 'Alpha', status: 'completed', position: 0, completed_at: '2026-01-05T00:00:00Z' }),
];

function routes() {
  return mockFetch((c) => {
    if (c.url === '/v1/projects') return { body: [{ id: 'prj_1', name: 'Flow', created_at: '', updated_at: '' }] };
    if (c.url === '/v1/instances') return { body: [instance] };
    if (c.url === '/v1/templates/tpl_1') return { body: planningTemplate };
    if (c.url === '/v1/milestones?scope_type=project&scope_id=prj_1') return { body: projectMilestones };
    if (c.url === '/v1/milestones?scope_type=org&scope_id=default') return { body: [] };
    if (c.url === '/v1/milestones/ms_a1/items') {
      return { body: [workItem({ id: 'wi_b', title: 'Second', rank: 2, milestone_id: 'ms_a1', current_step_id: 'stp_done' }), workItem({ id: 'wi_a', title: 'First', rank: 1, milestone_id: 'ms_a1' })] };
    }
    if (/^\/v1\/milestones\/ms_\w+\/items$/.test(c.url)) return { body: [] };
    if (c.url === '/v1/milestones/reorder') return { body: [] };
    if (c.url.endsWith('/activate')) return { body: projectMilestones[2] };
    if (c.url.endsWith('/complete')) return { body: { milestone: projectMilestones[0], carried_items: 1 } };
    if (c.url === '/v1/milestones' && c.method === 'POST') return { status: 201, body: milestone({ id: 'ms_new' }) };
    return undefined;
  });
}

async function mount(opened: string[] = []) {
  const calls = routes();
  const el = document.createElement('div');
  render(() => <MilestonesView scope={{ scope_type: 'project', scope_id: 'prj_1' }} onOpenItem={(wi) => opened.push(wi.id)} />, el);
  await tick(40);
  return { el, calls };
}

afterEach(() => vi.unstubAllGlobals());

describe('MilestonesView', () => {
  it('lists ranked active milestones above the cutline with progress and ranked items', async () => {
    const opened: string[] = [];
    const { el } = await mount(opened);
    const ids = Array.from(el.querySelectorAll('[data-section]')).map((s) => s.getAttribute('data-section'));
    expect(ids).toEqual(['ms_a1', 'ms_a2', 'cutline', 'ms_p1', 'completed']);
    expect(el.querySelector('[data-section="ms_a1"]')!.textContent).toContain('#1');
    expect(el.querySelector('[data-progress="ms_a1"]')!.textContent).toContain('1/2 done');
    const rows = Array.from(el.querySelectorAll('[data-section="ms_a1"] tr[data-row]')).map((r) => r.getAttribute('data-row'));
    expect(rows).toEqual(['wi_a', 'wi_b']);
    expect(el.querySelector('[data-section="ms_a1"] tr[data-row="wi_a"]')!.textContent).toContain('Flow');
    click(el.querySelector('[data-section="ms_a1"] tr[data-row="wi_a"] [data-action="open-item"]'));
    expect(opened).toEqual(['wi_a']);
  });

  it('reorders active milestones', async () => {
    const { el, calls } = await mount();
    click(el.querySelector('[data-section="ms_a2"] [data-action="ms-up"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/milestones/reorder')!.body).toEqual({
      scope_type: 'project',
      scope_id: 'prj_1',
      status: 'active',
      milestone_ids: ['ms_a2', 'ms_a1'],
    });
  });

  it('activates a planned milestone at a chosen rank', async () => {
    const { el, calls } = await mount();
    const pos = el.querySelector('[data-section="ms_p1"] select[data-action="activate-position"]') as HTMLSelectElement;
    expect(Array.from(pos.options).map((o) => o.textContent)).toEqual(['as #1', 'as #2', 'as #3']);
    input(pos, '1');
    click(el.querySelector('[data-section="ms_p1"] void-button[data-action="activate"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/milestones/ms_p1/activate')!.body).toEqual({ position: 1 });
  });

  it('completes a milestone with carry-over and promote-next controls', async () => {
    const { el, calls } = await mount();
    click(el.querySelector('[data-section="ms_a1"] void-button[data-action="complete"]'));
    expect(el.querySelector('[data-testid="open-items"]')!.textContent).toContain('1 open item');
    input(el.querySelector('select[name="carry_over_milestone_id"]') as HTMLSelectElement, 'ms_p1');
    input(el.querySelector('select[name="promote_next"]') as HTMLSelectElement, 'false');
    click(el.querySelector('void-button[data-action="confirm-complete"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/milestones/ms_a1/complete')!.body).toEqual({ carry_over_milestone_id: 'ms_p1', promote_next: false });
  });

  it('creates a milestone in the selected scope', async () => {
    const { el, calls } = await mount();
    click(el.querySelector('void-button[data-action="new-milestone"]'));
    input(el.querySelector('void-dialog void-input[name="name"]'), 'Launch 2');
    expect(el.querySelector('void-dialog void-input[name="key"]')!.getAttribute('value')).toBe('launch-2');
    input(el.querySelector('void-dialog select[name="status"]') as HTMLSelectElement, 'active');
    click(el.querySelector('void-button[data-action="save-milestone"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/milestones' && c.method === 'POST')!.body).toMatchObject({
      key: 'launch-2',
      name: 'Launch 2',
      status: 'active',
      scope_type: 'project',
      scope_id: 'prj_1',
    });
  });

  it('switches scope to the org', async () => {
    const { el, calls } = await mount();
    input(el.querySelector('void-select[aria-label="Scope"] select') as HTMLSelectElement, 'org:default');
    await tick();
    expect(calls.some((c) => c.url === '/v1/milestones?scope_type=org&scope_id=default')).toBe(true);
    expect(el.textContent).toContain('No milestones');
  });
});
