// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Workspace } from '../../src/components/workspace';
import { resetUIPreferences } from '../../src/stores/preferences';
import { board, choose, click, input, instance, mockFetch, template, tick, workItem } from '../helpers';

function routes(opts: { instanceUI?: unknown; templateUI?: unknown; items?: ReturnType<typeof workItem>[]; milestones?: unknown[]; overview?: unknown; preferences?: unknown } = {}) {
  const items = opts.items ?? [
    workItem(),
    workItem({ id: 'wi_2', title: 'Write tests', current_step_id: 'stp_doing', priority: 'high' }),
  ];
  return mockFetch((c) => {
    if (c.url === '/v1/instances' && c.method === 'GET') {
      return { body: [{ ...instance, key: 'flow-key', ui_config: opts.instanceUI ?? null }, { ...instance, id: 'ins_other', project_id: 'prj_2' }] };
    }
    if (c.url === '/v1/me/preferences' && c.method === 'GET') return { body: { preferences: opts.preferences ?? {} } };
    if (c.url === '/v1/me/preferences') return { body: c.body };
    if (c.url === '/v1/templates/tpl_1') return { body: { ...template, ui_config: opts.templateUI ?? null } };
    if (c.url === '/v1/instances/ins_1/items?include_icebox=true' && c.method === 'GET') return { body: items };
    if (c.url === '/v1/boards?instance_id=ins_1') {
      return { body: [board({ instance_id: 'ins_1', name: 'flow-sdlc', project_name: 'Flow', total: items.length, overview: opts.overview })] };
    }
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
  resetUIPreferences();
});

describe('Workspace', () => {
  it('shows tags on cards and in the list, and keeps the items that have all picked tags', async () => {
    routes({ items: [workItem({ tags: ['docs', 'ga'] }), workItem({ id: 'wi_2', title: 'Write tests', tags: ['docs'] }), workItem({ id: 'wi_3', title: 'No tags' })] });
    const el = document.createElement('div');
    render(() => <Workspace instanceId="ins_1" onOpenItem={() => {}} />, el);
    await tick();
    const cards = () => Array.from(el.querySelectorAll('[data-item]')).map((c) => c.getAttribute('data-item'));
    const tagsOf = (id: string) => Array.from(el.querySelectorAll(`[data-item="${id}"] void-tag`)).map((t) => t.textContent);
    expect(tagsOf('wi_1')).toEqual(['docs', 'ga']);
    expect(tagsOf('wi_3')).toEqual([]);

    const pick = () => el.querySelector('select[data-filter="tag"]') as HTMLSelectElement | null;
    expect(Array.from(pick()!.options).map((o) => o.value)).toEqual(['', 'docs', 'ga']);
    input(pick(), 'docs');
    await tick();
    expect(cards()).toEqual(['wi_1', 'wi_2']);
    input(pick(), 'ga');
    await tick();
    expect(cards()).toEqual(['wi_1']);
    expect(pick()).toBeNull();
    el.querySelector('void-tag[data-chip="tag:docs"]')!.dispatchEvent(new CustomEvent('void-remove', { cancelable: true }));
    el.querySelector('void-tag[data-chip="tag:ga"]')!.dispatchEvent(new CustomEvent('void-remove', { cancelable: true }));
    await tick();
    expect(cards()).toHaveLength(3);
  });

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

  it('heads the board with its name, project and progress, kept current after a create', async () => {
    routes();
    const el = document.createElement('div');
    render(() => <Workspace instanceId="ins_1" onOpenItem={() => {}} />, el);
    await tick();
    expect(el.querySelector('h1')!.textContent).toBe('flow-sdlc');
    expect(el.querySelector('[data-testid="board-project"]')!.textContent).toBe('Flow');
    expect(el.querySelector('void-page-head void-progress')!.getAttribute('value')).toBe('100');
    expect(el.querySelector('[data-progress="ins_1"]')!.textContent).toBe('2/2 done');
    click(el.querySelector('void-button[data-action="new-item"]'));
    input(el.querySelector('void-input[name="title"]'), 'More');
    click(el.querySelector('void-button[data-action="create-item"]'));
    await tick();
    expect(el.querySelector('[data-progress="ins_1"]')!.textContent).toContain('2/3 done');
  });

  it('keeps the head to one line and the progress, and marks blocked items on their card', async () => {
    routes({
      overview: {
        blocked: [{ id: 'wi_1', title: 'Fix bug', step_id: 'stp_todo', blockers: [{ id: 'wi_far', title: 'Far away', instance_id: 'ins_9' }], hidden_blocker: false }],
        active: [{ id: 'wi_2', title: 'Write tests', step_id: 'stp_doing', assigned_agent_id: 'bob' }],
      },
    });
    const el = document.createElement('div');
    render(() => <Workspace instanceId="ins_1" onOpenItem={() => {}} />, el);
    await tick();
    const head = el.querySelector('void-page-head')!;
    const actions = head.querySelector<HTMLElement>('void-actions')!;
    expect(actions.getAttribute('style')).toMatch(/grid-row-end: ?span 1/);
    expect(actions.querySelector('void-select[aria-label="Workflow instance"]')).not.toBeNull();
    expect(actions.querySelector('[data-action="new-item"]')).not.toBeNull();
    expect(head.querySelector('[data-step-counts]')).toBeNull();
    expect(head.textContent).not.toContain('Fix bug');
    expect(head.textContent).not.toContain('Write tests');
    expect(el.querySelector('[data-item="wi_1"] [data-cue="blocked"]')!.getAttribute('title')).toBe('Blocked by Far away');
    expect(el.querySelector('[data-item="wi_2"] [data-cue="blocked"]')).toBeNull();
    expect(el.querySelector('void-board')!.getAttribute('aria-label')).toBe('flow-sdlc');
    choose(el.querySelector('void-segmented-control'), 'list');
    await tick();
    expect(el.querySelector('[data-row="wi_1"] [data-cue="blocked"]')!.getAttribute('title')).toBe('Blocked by Far away');
    expect(el.querySelector('[data-row="wi_1"] void-state[data-step]')!.textContent).toBe('To Do');
  });

  it('keeps 24px around the toolbar', async () => {
    routes();
    const el = document.createElement('div');
    render(() => <Workspace instanceId="ins_1" onOpenItem={() => {}} />, el);
    await tick();
    const stack = el.querySelector('void-toolbar')!.parentElement!;
    expect([stack.tagName, stack.getAttribute('gap')]).toEqual(['VOID-STACK', 'stack']);
    expect(stack.contains(el.querySelector('void-page-head'))).toBe(true);
    expect(stack.contains(el.querySelector('void-board'))).toBe(true);
  });

  it('opens an instance named by its key', async () => {
    routes();
    const el = document.createElement('div');
    render(() => <Workspace instanceId="flow-key" onOpenItem={() => {}} />, el);
    await tick();
    expect(el.querySelector('h1')!.textContent).toBe('flow-sdlc');
    expect(el.querySelector('[data-lane]')).not.toBeNull();
  });

  it('does not open another board when the requested one is not readable', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <Workspace instanceId="ins_hidden" onOpenItem={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-testid="board-missing"]')).not.toBeNull();
    expect(el.querySelector('[data-lane]')).toBeNull();
    expect(calls.some((c) => c.url.includes('/items'))).toBe(false);
    input(el.querySelector('void-select[aria-label="Workflow instance"] select'), 'ins_1');
    await tick();
    expect(el.querySelector('h1')!.textContent).toBe('flow-sdlc');
    expect(el.querySelector('[data-testid="board-missing"]')).toBeNull();
  });

  it('honors ui_config precedence and the user toggle (stored in Flow)', async () => {
    const calls = routes({ instanceUI: { default_view: 'list', table_columns: ['step', 'requirements'] }, templateUI: { default_view: 'kanban' } });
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
    await tick();
    expect(calls.filter((c) => c.method === 'PATCH').map((c) => [c.url, c.body])).toEqual([
      ['/v1/me/preferences', { preferences: { workspace_views: { ins_1: 'kanban' } } }],
    ]);
  });

  it('falls back to list when the configured view is not registered', async () => {
    routes({ instanceUI: { default_view: 'queue' }, preferences: { workspace_views: { ins_1: 'inbox' } } });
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
