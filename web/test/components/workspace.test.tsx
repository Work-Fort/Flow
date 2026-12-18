// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Workspace } from '../../src/components/workspace';
import { choose, click, input, instance, mockFetch, template, tick, workItem } from '../helpers';

function routes(opts: { instanceUI?: unknown; templateUI?: unknown; items?: ReturnType<typeof workItem>[]; milestones?: unknown[] } = {}) {
  const items = opts.items ?? [
    workItem(),
    workItem({ id: 'wi_2', title: 'Write tests', current_step_id: 'stp_doing', priority: 'high' }),
  ];
  return mockFetch((c) => {
    if (c.url === '/v1/instances' && c.method === 'GET') {
      return { body: [{ ...instance, ui_config: opts.instanceUI ?? null }, { ...instance, id: 'ins_other', project_id: 'prj_2' }] };
    }
    if (c.url === '/v1/templates/tpl_1') return { body: { ...template, ui_config: opts.templateUI ?? null } };
    if (c.url === '/v1/instances/ins_1/items?include_icebox=true' && c.method === 'GET') return { body: items };
    if (c.url.startsWith('/v1/milestones?') && c.method === 'GET') {
      const q = new URLSearchParams(c.url.split('?')[1]);
      return { body: (opts.milestones ?? []).filter((m) => (m as { scope_type: string }).scope_type === q.get('scope_type')) };
    }
    if (c.url.startsWith('/v1/items/') && c.method === 'PATCH') {
      const id = c.url.slice('/v1/items/'.length);
      const it = items.find((i) => i.id === id)!;
      Object.assign(it, c.body);
      return { body: it };
    }
    if (c.url === '/v1/instances/ins_1/items' && c.method === 'POST') {
      const created = workItem({ id: 'wi_new', ...(c.body as object) });
      items.push(created);
      return { status: 201, body: created };
    }
    return undefined;
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe('Workspace', () => {
  it('defaults to a kanban board with lanes ordered by step position', async () => {
    routes();
    const el = document.createElement('div');
    render(() => <Workspace projectId="prj_1" onOpenItem={() => {}} />, el);
    await tick();
    const lanes = Array.from(el.querySelectorAll('[data-lane]')).map((l) => l.getAttribute('data-lane'));
    expect(lanes).toEqual(['stp_todo', 'stp_doing', 'stp_review']);
    expect(el.textContent).toContain('Fix bug');
    expect(el.textContent).toContain('Write tests');
    // Instance picker is filtered to the project.
    expect(el.querySelectorAll('void-select[aria-label="Workflow instance"] option').length).toBe(1);
  });

  it('honors ui_config precedence and the user toggle (persisted locally)', async () => {
    routes({ instanceUI: { default_view: 'list', table_columns: ['step', 'requirements'] }, templateUI: { default_view: 'kanban' } });
    const el = document.createElement('div');
    const opened: string[] = [];
    render(() => <Workspace projectId="prj_1" onOpenItem={(wi) => opened.push(wi.id)} />, el);
    await tick();
    expect(el.querySelector('table')).not.toBeNull();
    const headers = Array.from(el.querySelectorAll('th')).map((th) => th.textContent);
    expect(headers).toEqual(['Title', 'Step', 'Requirements', 'Plan']);
    expect(el.textContent).toContain('a, b');

    click(el.querySelector('table [data-action="open-item"]'));
    expect(opened).toEqual(['wi_1']);

    expect(el.querySelector('void-segmented-control-item[data-view="kanban"]')).not.toBeNull();
    choose(el.querySelector('void-segmented-control[aria-label="View"]'), 'kanban');
    expect(el.querySelector('[data-lane]')).not.toBeNull();
    expect(localStorage.getItem('flow.workspace.view.ins_1')).toBe('kanban');
  });

  it('falls back to list when the configured view is not registered', async () => {
    routes({ instanceUI: { default_view: 'queue' } });
    localStorage.setItem('flow.workspace.view.ins_1', 'inbox');
    const el = document.createElement('div');
    render(() => <Workspace projectId="prj_1" onOpenItem={() => {}} />, el);
    await tick();
    // queue/inbox are unknown; template has 3 steps so the default (kanban) applies.
    expect(el.querySelector('[data-lane]')).not.toBeNull();
  });

  it('filters by search text', async () => {
    routes({ instanceUI: { default_view: 'list' } });
    const el = document.createElement('div');
    render(() => <Workspace projectId="prj_1" onOpenItem={() => {}} />, el);
    await tick();
    input(el.querySelector('void-input[type="search"]'), 'tests');
    expect(el.textContent).toContain('Write tests');
    expect(el.textContent).not.toContain('Fix bug');
  });

  it('quick-creates an item via POST /v1/instances/{id}/items', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <Workspace projectId="prj_1" onOpenItem={() => {}} />, el);
    await tick();
    click(el.querySelector('void-button[data-action="new-item"]'));
    input(el.querySelector('void-input[name="title"]'), 'Login broken');
    input(el.querySelector('select[name="priority"]') as HTMLSelectElement, 'high');
    click(el.querySelector('void-button[data-action="create-item"]'));
    await tick();
    const post = calls.find((c) => c.method === 'POST');
    expect(post).toMatchObject({ url: '/v1/instances/ins_1/items', body: { title: 'Login broken', priority: 'high' } });
    expect(el.textContent).toContain('Login broken');
  });
});
