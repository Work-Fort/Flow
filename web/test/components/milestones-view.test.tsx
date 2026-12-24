// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { MilestonesView } from '../../src/components/milestones-view';
import { choose, click, input, instance, milestone, mockFetch, planningTemplate, tick, workItem } from '../helpers';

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
    if (c.url === '/v1/milestones/ms_a1/items?include_linked=true') {
      return { body: [workItem({ id: 'wi_b', title: 'Second', rank: 2, milestone_id: 'ms_a1', current_step_id: 'stp_done' }), workItem({ id: 'wi_a', title: 'First', rank: 1, milestone_id: 'ms_a1' })] };
    }
    if (/^\/v1\/milestones\/ms_\w+\/items\?include_linked=true$/.test(c.url)) return { body: [] };
    if (c.url.endsWith('/links')) return { body: { children: [], parents: [] } };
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

const control = (el: Element, label: string) => el.querySelector(`void-segmented-control[aria-label="${label}"]`);

afterEach(() => vi.unstubAllGlobals());

describe('MilestonesView', () => {
  it('lists ranked active milestones above the cutline with progress and ranked items', async () => {
    const opened: string[] = [];
    const { el } = await mount(opened);
    const ids = Array.from(el.querySelectorAll('[data-section]')).map((s) => s.getAttribute('data-section'));
    expect(ids).toEqual(['ms_a1', 'ms_a2', 'cutline', 'ms_p1', 'completed']);
    expect(el.querySelector('[data-section="ms_a1"]')!.textContent).toContain('#1');
    expect(el.querySelector('[data-progress="ms_a1"]')!.textContent).toContain('1/2 done');
    choose(control(el, 'View'), 'list');
    const rows = Array.from(el.querySelectorAll('[data-section="ms_a1"] tr[data-row]')).map((r) => r.getAttribute('data-row'));
    expect(rows).toEqual(['wi_a', 'wi_b']);
    expect(el.querySelector('[data-section="ms_a1"] tr[data-row="wi_a"] [data-origin]')!.textContent).toBe('flow-sdlc');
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

/** An org milestone with items of two projects and templates, one rolled up from a linked project milestone. */
const launch = milestone({ id: 'ms_org', key: 'launch', name: 'Launch', scope_type: 'org', scope_id: 'default' });
const child = milestone({ id: 'ms_child', key: 'infra-ga', name: 'Infra GA', scope_id: 'prj_2' });
const other = milestone({ id: 'ms_other', key: 'docs', name: 'Docs', scope_type: 'team', scope_id: 'writers' });
const parent = milestone({ id: 'ms_parent', key: 'year', name: 'Year', scope_type: 'org', scope_id: 'default' });
const infraTemplate = {
  ...planningTemplate,
  id: 'tpl_2',
  steps: [
    { id: 'stp_req', template_id: 'tpl_2', key: 'requested', name: 'Requested', type: 'task', position: 0 },
    { id: 'stp_ver', template_id: 'tpl_2', key: 'verifying', name: 'Verifying', type: 'task', position: 1 },
    { id: 'stp_live', template_id: 'tpl_2', key: 'live', name: 'Live', type: 'task', position: 2 },
  ],
  transitions: [
    { id: 't1', template_id: 'tpl_2', key: 'go', name: 'Go', from_step_id: 'stp_req', to_step_id: 'stp_ver' },
    { id: 't2', template_id: 'tpl_2', key: 'ok', name: 'OK', from_step_id: 'stp_ver', to_step_id: 'stp_live' },
  ],
};

async function mountOrg(over: { linkFails?: boolean; opened?: string[] } = {}) {
  let children = [child];
  const calls = mockFetch((c) => {
    if (c.url === '/v1/projects') return { body: [{ id: 'prj_1', name: 'workfort' }, { id: 'prj_2', name: 'infrastructure' }] };
    if (c.url === '/v1/instances') {
      return { body: [instance, { ...instance, id: 'ins_2', name: 'infrastructure-ops', project_id: 'prj_2', template_id: 'tpl_2' }] };
    }
    if (c.url === '/v1/templates/tpl_1') return { body: planningTemplate };
    if (c.url === '/v1/templates/tpl_2') return { body: infraTemplate };
    if (c.url === '/v1/milestones?scope_type=org&scope_id=default') return { body: [launch] };
    if (c.url === '/v1/milestones?scope_type=project&scope_id=prj_2') return { body: [child] };
    if (c.url === '/v1/milestones') return { body: [launch, child, other, parent] };
    if (c.url === '/v1/milestones/ms_org/items?include_linked=true') {
      return {
        body: [
          workItem({ id: 'wi_low', title: 'Low', priority: 'low', rank: 1, milestone_id: 'ms_org' }),
          workItem({ id: 'wi_norm', title: 'Normal', rank: 2, milestone_id: 'ms_org' }),
          workItem({ id: 'wi_crit', title: 'Critical', priority: 'critical', rank: 3, milestone_id: 'ms_org' }),
          workItem({ id: 'wi_infra', title: 'Cluster', instance_id: 'ins_2', priority: 'high', rank: 1, milestone_id: 'ms_child', current_step_id: 'stp_ver' }),
          workItem({ id: 'wi_live', title: 'DNS', instance_id: 'ins_2', rank: 2, milestone_id: 'ms_child', current_step_id: 'stp_live' }),
        ],
      };
    }
    if (c.url === '/v1/milestones/ms_org/links' && c.method === 'POST') {
      if (over.linkFails) return { status: 422, body: { detail: 'link would close a cycle' } };
      children = [child, other];
      return { status: 201, body: { children, parents: [parent] } };
    }
    if (c.url === '/v1/milestones/ms_org/links') return { body: { children, parents: [parent] } };
    if (c.url === '/v1/milestones/ms_org/links/ms_child' && c.method === 'DELETE') {
      children = [];
      return { status: 204 };
    }
    if (c.url.endsWith('/links')) return { body: { children: [], parents: [] } };
    if (c.url.includes('/items?')) return { body: [] };
    return undefined;
  });
  const el = document.createElement('div');
  render(() => <MilestonesView onOpenItem={() => {}} onMilestoneOpen={(m) => over.opened?.push(m.id)} />, el);
  await tick(40);
  return { el, calls };
}

const itemIds = (root: Element, sel = '[data-item]', attr = 'data-item') => Array.from(root.querySelectorAll(sel)).map((e) => e.getAttribute(attr));

describe('MilestonesView board', () => {
  it('defaults to a board of the template steps when all items share one', async () => {
    const { el } = await mount();
    const board = el.querySelector('[data-section="ms_a1"] void-board')!;
    expect(board.getAttribute('role')).toBe('group');
    expect(board.getAttribute('aria-label')).toBe('GA board');
    expect(itemIds(board, '[data-lane]', 'data-lane')).toEqual(['stp_todo', 'stp_doing', 'stp_review', 'stp_done']);
    expect(itemIds(board.querySelector('[data-lane="stp_done"]')!)).toEqual(['wi_b']);
    expect(board.querySelector('[data-step]')).toBeNull();
    expect(board.querySelector('[data-item="wi_a"] [data-origin]')!.textContent).toBe('flow-sdlc');
    expect(board.querySelector('[data-linked-milestone]')).toBeNull();
  });

  it('shows lifecycle lanes, origins and rolled-up items across templates and projects', async () => {
    const { el } = await mountOrg();
    const board = el.querySelector('void-board')!;
    expect(Array.from(board.querySelectorAll('h4')).map((h) => h.textContent)).toEqual(['Not Started', 'In Progress', 'Review & Gate', 'Done']);
    expect(itemIds(board.querySelector('[data-lane="not_started"]')!)).toEqual(['wi_crit', 'wi_norm', 'wi_low']);
    const card = board.querySelector('[data-lane="review"] [data-item="wi_infra"]')!;
    expect(card.querySelector('[data-step]')!.textContent).toBe('Verifying');
    expect(card.querySelector('[data-priority]')!.textContent).toBe('high');
    expect(card.querySelector('[data-origin]')!.textContent).toBe('infrastructure · infrastructure-ops');
    expect(card.querySelector('[data-linked-milestone]')!.textContent).toBe('Infra GA');
    expect(el.querySelector('[data-progress="ms_org"]')!.textContent).toBe('1/5 done');
  });

  it('switches to a list in priority order', async () => {
    const { el } = await mountOrg();
    choose(control(el, 'View'), 'list');
    expect(el.querySelector('void-board')).toBeNull();
    expect(itemIds(el, 'tr[data-row]', 'data-row')).toEqual(['wi_crit', 'wi_infra', 'wi_norm', 'wi_live', 'wi_low']);
    expect(el.querySelector('tr[data-row="wi_infra"]')!.textContent).toContain('infrastructure · infrastructure-ops');
  });

  it('groups by workflow and by project in collapsible sections with their own board or list', async () => {
    const { el } = await mountOrg();
    choose(control(el, 'Group by'), 'workflow');
    const flow = () => el.querySelector('[data-section="ms_org-workflow-ins_1"]')!;
    const ops = () => el.querySelector('[data-section="ms_org-workflow-ins_2"]')!;
    expect(ops().querySelector('h4')!.textContent).toBe('infrastructure-ops');
    // Smaller than the milestone heading around it, its toggle on the same edge.
    expect((ops().querySelector('h4') as HTMLElement).style.fontSize).toBe('var(--void-type-body-size)');
    expect((el.querySelector('[data-section="ms_org"] h3') as HTMLElement).style.fontSize).toBe('');
    expect(Array.from(el.querySelectorAll<HTMLElement>('[data-section-toggle]')).every((b) => /^0(px)?$/.test(b.style.marginInlineEnd))).toBe(true);
    expect(ops().querySelector('[data-section-count]')!.textContent).toBe('2');
    expect(ops().querySelector('[data-progress]')!.textContent).toBe('1/2 done');
    // One template per group: its exact steps.
    expect(itemIds(ops(), '[data-lane]', 'data-lane')).toEqual(['stp_req', 'stp_ver', 'stp_live']);
    expect(itemIds(flow())).toEqual(['wi_crit', 'wi_norm', 'wi_low']);
    click(ops().querySelector('[data-section-toggle]'));
    expect(ops().querySelector('void-board')).toBeNull();
    expect(flow().querySelector('void-board')).not.toBeNull();

    choose(control(el, 'Group by'), 'project');
    expect(itemIds(el, '[data-section^="ms_org-project-"]', 'data-section')).toEqual(['ms_org-project-prj_2', 'ms_org-project-prj_1']);
    choose(control(el, 'View'), 'list');
    expect(itemIds(el.querySelector('[data-section="ms_org-project-prj_1"]')!, 'tr[data-row]', 'data-row')).toEqual(['wi_crit', 'wi_norm', 'wi_low']);
  });

  it('counts only its own open items as carried over', async () => {
    const { el } = await mountOrg();
    click(el.querySelector('[data-section="ms_org"] void-button[data-action="complete"]'));
    expect(el.querySelector('[data-testid="open-items"]')!.textContent).toContain('3 open items');
  });

  it('opens a linked milestone in its own scope', async () => {
    const opened: string[] = [];
    const { el, calls } = await mountOrg({ opened });
    const chip = el.querySelector('[data-links="ms_org"] a[data-milestone="ms_child"]')!;
    expect(chip.getAttribute('href')).toBe('/flow/milestones/ms_child');
    click(chip);
    await tick(40);
    expect(opened).toEqual(['ms_child']);
    expect(calls.some((c) => c.url === '/v1/milestones?scope_type=project&scope_id=prj_2')).toBe(true);
    expect(el.querySelector('[data-section="ms_child"]')).not.toBeNull();
  });

  it('links and unlinks milestones of any scope', async () => {
    const { el, calls } = await mountOrg();
    click(el.querySelector('[data-section="ms_org"] void-button[data-action="links"]'));
    await tick();
    const dialog = el.querySelector('void-dialog[aria-label="Link milestones"]')!;
    const list = (name: string) => itemIds(dialog, `[data-list="${name}"] [data-milestone]`, 'data-milestone');
    expect(list('linked')).toEqual(['ms_child']);
    // Neither itself nor its parent, which would close a cycle.
    expect(list('candidates')).toEqual(['ms_other']);
    input(dialog.querySelector('void-input'), 'nothing');
    expect(list('candidates')).toEqual([]);
    input(dialog.querySelector('void-input'), 'team writers');
    click(dialog.querySelector('[data-action="link-milestone"]'));
    await tick(40);
    expect(calls.find((c) => c.method === 'POST')).toMatchObject({ url: '/v1/milestones/ms_org/links', body: { child_milestone_id: 'ms_other' } });
    expect(list('linked')).toEqual(['ms_child', 'ms_other']);
    click(dialog.querySelector('[data-list="linked"] [data-milestone="ms_child"] [data-action="unlink-milestone"]'));
    await tick(40);
    expect(calls.some((c) => c.method === 'DELETE' && c.url === '/v1/milestones/ms_org/links/ms_child')).toBe(true);
    expect(el.querySelector('[data-links="ms_org"]')).toBeNull();
  });

  it('shows why a link was refused', async () => {
    const { el } = await mountOrg({ linkFails: true });
    click(el.querySelector('[data-section="ms_org"] void-button[data-action="links"]'));
    await tick();
    click(el.querySelector('[data-action="link-milestone"]'));
    await tick();
    expect(el.querySelector('[data-testid="link-error"]')!.textContent).toContain('link would close a cycle');
  });
});
