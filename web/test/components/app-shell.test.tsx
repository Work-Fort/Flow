// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppShell } from '../../src/components/app-shell';
import { click, tick, crowdedRows } from '../helpers';

// AppShell owns routing; its screens are stubbed with buttons that fire the
// callbacks it passes them.
const api = vi.hoisted(() => ({ gets: [] as string[], deny: {} as Record<string, number>, needs: 0 }));
vi.mock('../../src/client', () => {
  class FlowAPIError extends Error {
    constructor(public status: number, message: string) { super(message); }
  }
  return { FlowAPIError, flowAPI: {
    get: (url: string) => {
      api.gets.push(url);
      const status = api.deny[url.split('?')[0]!];
      if (status) return Promise.reject(new FlowAPIError(status, 'no'));
      if (url === '/v1/me/action-summary') return Promise.resolve({ assigned_count: api.needs, approval_count: 0, total_count: api.needs });
      const id = decodeURIComponent(url.split('/').pop()!);
      return Promise.resolve({ id, name: `Project ${id}` });
    },
  } };
});
vi.mock('../../src/components/project-wizard', () => ({
  ProjectWizard: (p: { fort?: string; runId?: string; onRun: (id: string) => void; onBack: () => void; onOpenBoard: (id: string) => void }) => (
    <div data-view="wizard" data-fort={p.fort ?? ''} data-run={p.runId ?? ''}>
      <button data-action="run" onClick={() => p.onRun('run_1')} />
      <button data-action="back" onClick={() => p.onBack()} />
      <button data-action="board" onClick={() => p.onOpenBoard('ins_9')} />
    </div>
  ),
}));
vi.mock('../../src/components/agent-pool-view', () => ({ AgentPoolView: () => <div data-view="agents" /> }));
vi.mock('../../src/components/audit-log-view', () => ({
  AuditLogView: (p: { project: { id: string } | null }) => <div data-view="audit" data-project={p.project?.id ?? ''} />,
}));
vi.mock('../../src/components/project-list', () => ({
  ProjectList: (p: { onSelect: (p: unknown) => void }) => (
    <div data-view="project-list">
      <button data-action="select" onClick={() => p.onSelect({ id: 'prj_1', name: 'One' })} />
    </div>
  ),
}));
vi.mock('../../src/components/project-detail', () => ({
  ProjectDetail: (p: { project: { id: string }; onBack: () => void; onDeleted: () => void }) => (
    <div data-view="project-detail" data-project={p.project.id}>
      <button data-action="back" onClick={() => p.onBack()} />
      <button data-action="delete" onClick={() => p.onDeleted()} />
    </div>
  ),
}));
vi.mock('../../src/components/workspace', () => ({
  Workspace: (p: {
    projectId: string | null;
    instanceId: string | null;
    onInstanceChange: (id: string) => void;
    onOpenItem: (wi: unknown, inst: unknown) => void;
  }) => (
    <div data-view="workspace" data-project={p.projectId ?? ''} data-instance={p.instanceId ?? ''}>
      <button data-action="instance" onClick={() => p.onInstanceChange('ins_2')} />
      <button data-action="open" onClick={() => p.onOpenItem({ id: 'wi_1', instance_id: 'ins_1' }, { id: 'ins_1' })} />
    </div>
  ),
}));
vi.mock('../../src/components/boards-view', () => ({
  BoardsView: (p: { query: string; onQueryChange: (q: string) => void; boardHref: (id: string) => string; onOpenBoard: (id: string) => void }) => (
    <div data-view="boards" data-query={p.query} data-href={p.boardHref('ins_7')}>
      <button data-action="search" onClick={() => p.onQueryChange('clu')} />
      <button data-action="open" onClick={() => p.onOpenBoard('ins_7')} />
    </div>
  ),
}));
vi.mock('../../src/components/template-setup', () => ({
  TemplateSetup: (p: { templateId: string; fort?: string; boardsHref: string; onLeave: () => void; onStarted: (id: string) => void }) => (
    <div data-view="setup" data-template={p.templateId} data-fort={p.fort ?? ''} data-href={p.boardsHref}>
      <button data-action="leave" onClick={() => p.onLeave()} />
      <button data-action="started" onClick={() => p.onStarted('ins_new')} />
    </div>
  ),
}));
vi.mock('../../src/components/action-queue', () => ({
  ActionQueue: (p: {
    mode: string;
    filters: Record<string, string>;
    drawerItemId: string | null;
    onNavigate: (change: Record<string, unknown>, history: 'push' | 'replace') => void;
    onOpenDetail: (id: string, entry?: unknown) => void;
    onOpenBoard: () => void;
  }) => (
    <div data-view="queue" data-mode={p.mode} data-filters={new URLSearchParams(p.filters).toString()} data-drawer={p.drawerItemId ?? ''}>
      <button data-action="filter" onClick={() => p.onNavigate({ filters: { ...p.filters, priority: 'high' } }, 'replace')} />
      <button data-action="drawer" onClick={() => p.onNavigate({ drawerItemId: 'wi_5' }, 'push')} />
      <button data-action="close-drawer" onClick={() => p.onNavigate({ drawerItemId: null }, 'push')} />
      <button data-action="detail" onClick={() => p.onOpenDetail('wi_5', { id: 'wi_5', instance_id: 'ins_5' })} />
      <button data-action="board" onClick={() => p.onOpenBoard()} />
    </div>
  ),
}));
vi.mock('../../src/components/work-item-detail', () => ({
  WorkItemDetail: (p: { itemId: string; onBack: () => void; backLabel?: string; onOpenBoard: (id: string) => void }) => (
    <div data-view="item" data-item={p.itemId} data-back={p.backLabel ?? ''}>
      <button data-action="back" onClick={() => p.onBack()} />
      <button data-action="board" onClick={() => p.onOpenBoard('ins_8')} />
    </div>
  ),
}));
vi.mock('../../src/components/milestones-view', () => ({
  MilestonesView: (p: {
    scope: { scope_type: string; scope_id: string } | null;
    milestoneId: string | null;
    onScopeChange?: (s: { scope_type: string; scope_id: string }) => void;
    onOpenItem: (wi: unknown) => void;
    onMilestoneOpen?: (m: { id: string; scope_type: string; scope_id: string }) => void;
    milestoneHref?: (m: { id: string }) => string;
  }) => (
    <div data-view="milestones" data-scope={p.scope ? `${p.scope.scope_type}:${p.scope.scope_id}` : ''} data-milestone={p.milestoneId ?? ''}>
      <button data-action="scope" onClick={() => p.onScopeChange?.({ scope_type: 'team', scope_id: 't1' })} />
      <button data-action="open" onClick={() => p.onOpenItem({ id: 'wi_9', instance_id: 'ins_3' })} />
      <button
        data-action="linked"
        data-href={p.milestoneHref?.({ id: 'ms_2' })}
        onClick={() => p.onMilestoneOpen?.({ id: 'ms_2', scope_type: 'project', scope_id: 'p2' })}
      />
    </div>
  ),
}));

const url = () => `${window.location.pathname}${window.location.search}`;
let push: ReturnType<typeof vi.spyOn>;
let replace: ReturnType<typeof vi.spyOn>;
let dispose: (() => void) | undefined;

function mount(path: string, props: { route?: string; fort?: string } = {}) {
  window.history.replaceState(null, '', path);
  push = vi.spyOn(window.history, 'pushState');
  replace = vi.spyOn(window.history, 'replaceState');
  const el = document.createElement('div');
  dispose = render(() => <AppShell connected route={props.route} fort={props.fort} />, el);
  return el;
}

const view = (el: HTMLElement) => el.querySelector('[data-view]')!;
const nav = (el: HTMLElement, screen: string) => click(el.querySelector(`a[data-nav="${screen}"]`));
const act = (el: HTMLElement, action: string) => click(view(el).querySelector(`[data-action="${action}"]`));

async function back() {
  // jsdom fires popstate asynchronously, later on a busy machine.
  const popped = new Promise((done) => window.addEventListener('popstate', done, { once: true }));
  window.history.back();
  await popped;
  await tick();
  flush();
}

beforeEach(() => {
  api.gets = [];
  api.deny = {};
  api.needs = 0;
  window.history.replaceState(null, '', '/');
});

afterEach(() => {
  dispose?.();
  dispose = undefined;
  vi.restoreAllMocks();
});

describe('AppShell sidebar', () => {
  const sections = (el: HTMLElement) => Array.from(el.querySelectorAll('void-sidebar void-nav-links > a')).map((a) => a.getAttribute('data-nav'));
  const ALL = ['inbox', 'work-items', 'boards', 'milestones', 'projects', 'agents', 'audit', 'settings'];

  it('lists the eight sections in order, each with an icon, and nothing under More', async () => {
    api.needs = 3;
    const el = mount('/flow');
    await tick();
    expect(el.querySelector('void-shell')!.getAttribute('nav')).toBe('side');
    expect(el.querySelector('void-sidebar > void-brand')!.textContent!.trim()).toBe('Workflows');
    expect(el.querySelector('void-brand svg')!.getAttribute('aria-hidden')).toBe('true');
    expect(sections(el)).toEqual(ALL);
    const links = Array.from(el.querySelectorAll('void-nav-links > a'));
    expect(links.map((a) => a.textContent!.trim())).toEqual(['Action Queue 3', 'Issues', 'Boards', 'Milestones', 'Projects', 'Agents', 'Audit', 'Settings']);
    expect(links.every((a) => a.querySelector('svg[aria-hidden="true"]'))).toBe(true);
    expect(Array.from(el.querySelectorAll('void-nav-links void-badge')).map((b) => [b.closest('a')!.getAttribute('data-nav'), b.getAttribute('color')])).toEqual([['inbox', 'error']]);
    expect(el.querySelector('void-nav-menu, void-nav-bar')).toBeNull();
  });

  it('marks only the current section', async () => {
    const el = mount('/flow');
    await tick();
    for (const screen of ALL) {
      nav(el, screen);
      await tick();
      expect(Array.from(el.querySelectorAll('[aria-current]')).map((a) => a.getAttribute('data-nav'))).toEqual([screen]);
    }
  });

  it('leaves out the sections the caller may not open', async () => {
    api.deny = { '/v1/projects': 403, '/v1/agents': 404, '/v1/audit': 403 };
    const el = mount('/flow');
    expect(sections(el)).toEqual(['inbox', 'work-items', 'boards', 'milestones', 'settings']);
    await tick();
    expect(sections(el)).toEqual(['inbox', 'work-items', 'boards', 'milestones', 'settings']);
  });

  it('keeps a section whose check failed for another reason', async () => {
    api.deny = { '/v1/agents': 502 };
    const el = mount('/flow');
    await tick();
    expect(sections(el)).toEqual(ALL);
  });

  it('asks for the audit log of the selected project', async () => {
    const el = mount('/flow/projects', { route: '/flow/projects' });
    await tick();
    expect(api.gets).toContain('/v1/audit?limit=1');
    act(el, 'select');
    await tick();
    expect(api.gets).toContain('/v1/audit?limit=1&project_id=prj_1');
  });
});

describe('AppShell route sync', () => {
  it('uses the whole width on every screen', async () => {
    const el = mount('/flow');
    await tick();
    for (const screen of ['work-items', 'boards', 'milestones', 'projects', 'agents', 'audit']) {
      nav(el, screen);
      await tick();
      expect(el.querySelector('void-page')!.getAttribute('width')).toBe('full');
    }
  });

  it('restores the initial route from props.route without touching history', async () => {
    const el = mount('/forts/main/flow/work-items/wi_7?project_id=prj_1', {
      route: '/forts/main/flow/work-items/wi_7?project_id=prj_1',
      fort: 'main',
    });
    await tick();
    expect(view(el).getAttribute('data-view')).toBe('item');
    expect(view(el).getAttribute('data-item')).toBe('wi_7');
    expect(push).not.toHaveBeenCalled();
    expect(replace).not.toHaveBeenCalled();
  });

  it('falls back to window.location when props.route is absent', async () => {
    const el = mount('/flow/milestones?scope_type=team&scope_id=t9');
    await tick();
    expect(view(el).getAttribute('data-scope')).toBe('team:t9');
    expect(push).not.toHaveBeenCalled();
  });

  it('strips one-shot jump params from the URL on restore', async () => {
    mount('/flow/work-items/wi_7?seq=4&message_id=9');
    await tick();
    expect(push).not.toHaveBeenCalled();
    expect(url()).toBe('/flow/work-items/wi_7');
  });

  it('pushes top-level navigation under the fort base', async () => {
    const el = mount('/forts/main/flow/projects', { route: '/forts/main/flow/projects', fort: 'main' });
    await tick();
    nav(el, 'agents');
    expect(url()).toBe('/forts/main/flow/agents');
    nav(el, 'milestones');
    expect(url()).toBe('/forts/main/flow/milestones');
    nav(el, 'audit');
    expect(url()).toBe('/forts/main/flow/audit');
    nav(el, 'work-items');
    expect(url()).toBe('/forts/main/flow/work-items');
    nav(el, 'projects');
    expect(url()).toBe('/forts/main/flow/projects');
    expect(push).toHaveBeenCalledTimes(5);
    expect(replace).not.toHaveBeenCalled();
    // Clicking the current screen again does not add history.
    nav(el, 'projects');
    expect(push).toHaveBeenCalledTimes(5);
  });

  it('syncs project open, back and delete', async () => {
    const el = mount('/flow/projects', { route: '/flow/projects' });
    await tick();
    act(el, 'select');
    expect(url()).toBe('/flow/projects/prj_1');
    act(el, 'back');
    expect(url()).toBe('/flow/projects');
    expect(push).toHaveBeenCalledTimes(2);
    act(el, 'select');
    act(el, 'delete');
    expect(url()).toBe('/flow/projects');
    expect(replace).toHaveBeenCalledTimes(1);
  });

  it('opens the project wizard from the list, keeps its run in the URL and returns', async () => {
    const el = mount('/forts/main/flow/projects', { route: '/forts/main/flow/projects', fort: 'main' });
    await tick();
    click(Array.from(el.querySelectorAll('void-button')).find((b) => b.textContent === 'New project'));
    expect(url()).toBe('/forts/main/flow/projects/new');
    expect(view(el).getAttribute('data-view')).toBe('wizard');
    expect(view(el).getAttribute('data-fort')).toBe('main');
    act(el, 'run');
    expect(url()).toBe('/forts/main/flow/projects/new?run=run_1');
    expect(view(el).getAttribute('data-run')).toBe('run_1');
    act(el, 'back');
    expect(url()).toBe('/forts/main/flow/projects');
    expect(view(el).getAttribute('data-view')).toBe('project-list');
    await back();
    expect(view(el).getAttribute('data-run')).toBe('run_1');
    act(el, 'board');
    expect(url()).toBe('/forts/main/flow/work-items?view=board&instance_id=ins_9');
  });

  it('restores the project wizard from a deep link, and the nav leaves it', async () => {
    const el = mount('/flow/projects/new?run=run_4', { route: '/flow/projects/new?run=run_4' });
    await tick();
    expect(view(el).getAttribute('data-run')).toBe('run_4');
    expect(push).not.toHaveBeenCalled();
    nav(el, 'projects');
    expect(view(el).getAttribute('data-view')).toBe('project-list');
    expect(url()).toBe('/flow/projects');
  });

  it('syncs work item open/back and replaces on instance switch', async () => {
    const el = mount('/flow/work-items?view=board', { route: '/flow/work-items?view=board' });
    await tick();
    act(el, 'instance');
    expect(url()).toBe('/flow/work-items?view=board&instance_id=ins_2');
    expect(replace).toHaveBeenCalledTimes(1);
    expect(push).not.toHaveBeenCalled();
    act(el, 'open');
    expect(url()).toBe('/flow/work-items/wi_1');
    act(el, 'back');
    expect(url()).toBe('/flow/work-items?view=board&instance_id=ins_1');
    expect(push).toHaveBeenCalledTimes(2);
  });

  it('pushes the URL of a linked milestone without remounting the view', async () => {
    const el = mount('/forts/main/flow/milestones/ms_1', { route: '/flow/milestones/ms_1', fort: 'main' });
    await tick();
    const before = view(el);
    expect(before.querySelector('[data-action="linked"]')!.getAttribute('data-href')).toBe('/forts/main/flow/milestones/ms_2');
    act(el, 'linked');
    expect(url()).toBe('/forts/main/flow/milestones/ms_2');
    expect(push).toHaveBeenCalledTimes(1);
    expect(view(el)).toBe(before);
  });

  it('replaces on milestone scope switch and pushes when opening an item', async () => {
    const el = mount('/flow/milestones/ms_1', { route: '/flow/milestones/ms_1' });
    await tick();
    act(el, 'scope');
    expect(url()).toBe('/flow/milestones?scope_type=team&scope_id=t1');
    expect(replace).toHaveBeenCalledTimes(1);
    expect(push).not.toHaveBeenCalled();
    act(el, 'open');
    expect(view(el).getAttribute('data-item')).toBe('wi_9');
    expect(url()).toBe('/flow/work-items/wi_9');
    expect(push).toHaveBeenCalledTimes(1);
  });

  it('resets milestones to the unfocused list on nav click after a deep link and scope switch', async () => {
    const el = mount('/flow/milestones/ms_1', { route: '/flow/milestones/ms_1' });
    await tick();
    act(el, 'scope');
    expect(url()).toBe('/flow/milestones?scope_type=team&scope_id=t1');
    // Same screen: URL and view both return to the default unfocused list.
    nav(el, 'milestones');
    expect(url()).toBe('/flow/milestones');
    // No scope prop: MilestonesView falls back to org:default itself.
    expect(view(el).getAttribute('data-scope')).toBe('');
    expect(view(el).getAttribute('data-milestone')).toBe('');
    // From another screen: the stale ms_1 deep link is not re-opened.
    nav(el, 'agents');
    nav(el, 'milestones');
    expect(url()).toBe('/flow/milestones');
    expect(view(el).getAttribute('data-milestone')).toBe('');
  });

  it('does not re-open a milestone deep link when returning via nav', async () => {
    const el = mount('/flow/milestones/ms_1', { route: '/flow/milestones/ms_1' });
    await tick();
    nav(el, 'agents');
    nav(el, 'milestones');
    expect(url()).toBe('/flow/milestones');
    expect(view(el).getAttribute('data-milestone')).toBe('');
  });

  it('does not clobber another service URL', async () => {
    const el = mount('/hive/teams', { route: '/flow/projects' });
    await tick();
    nav(el, 'agents');
    expect(push).not.toHaveBeenCalled();
    expect(url()).toBe('/hive/teams');
  });

  it('restores the previous screen and selection on popstate without writing history', async () => {
    const el = mount('/flow/projects', { route: '/flow/projects' });
    await tick();
    act(el, 'select');
    nav(el, 'work-items');
    expect(url()).toBe('/flow/work-items?project_id=prj_1');
    expect(view(el).getAttribute('data-view')).toBe('queue');
    expect(view(el).getAttribute('data-filters')).toBe('project_id=prj_1');
    act(el, 'detail');
    expect(url()).toBe('/flow/work-items/wi_5?project_id=prj_1');
    push.mockClear();
    replace.mockClear();

    await back();
    expect(url()).toBe('/flow/work-items?project_id=prj_1');
    expect(view(el).getAttribute('data-view')).toBe('queue');
    expect(view(el).getAttribute('data-mode')).toBe('all');

    await back();
    expect(view(el).getAttribute('data-view')).toBe('project-detail');
    expect(view(el).getAttribute('data-project')).toBe('prj_1');

    await back();
    expect(url()).toBe('/flow/projects');
    expect(view(el).getAttribute('data-view')).toBe('project-list');

    expect(push).not.toHaveBeenCalled();
    expect(replace).not.toHaveBeenCalled();
  });
});

describe('AppShell action queue routing', () => {
  it('lands on the Action Queue at /flow', async () => {
    const el = mount('/flow', { route: '/flow' });
    await tick();
    expect(view(el).getAttribute('data-view')).toBe('queue');
    expect(view(el).getAttribute('data-mode')).toBe('needs');
    expect(el.querySelector('a[data-nav="inbox"]')!.getAttribute('aria-current')).toBe('page');
    expect(crowdedRows(el)).toEqual([]);
    expect(push).not.toHaveBeenCalled();
  });

  it('restores facets and the drawer from the URL', async () => {
    const el = mount('/flow/inbox?assignee=me&item=wi_3', { route: '/flow/inbox?assignee=me&item=wi_3' });
    await tick();
    expect(view(el).getAttribute('data-filters')).toBe('assignee=me');
    expect(view(el).getAttribute('data-drawer')).toBe('wi_3');
  });

  it('syncs the sidebar entry, facets and the drawer to the URL', async () => {
    const el = mount('/flow/inbox', { route: '/flow/inbox' });
    await tick();
    act(el, 'filter');
    expect(url()).toBe('/flow/inbox?priority=high');
    expect(replace).toHaveBeenCalledTimes(1);
    act(el, 'drawer');
    expect(url()).toBe('/flow/inbox?priority=high&item=wi_5');
    expect(view(el).getAttribute('data-drawer')).toBe('wi_5');
    act(el, 'close-drawer');
    expect(url()).toBe('/flow/inbox?priority=high');
    nav(el, 'work-items');
    expect(url()).toBe('/flow/work-items');
    expect(view(el).getAttribute('data-mode')).toBe('all');
    expect(el.querySelector('a[data-nav="work-items"]')!.getAttribute('aria-current')).toBe('page');
    act(el, 'filter');
    nav(el, 'inbox');
    // Each page starts with its own filters.
    expect(url()).toBe('/flow/inbox');
    expect(view(el).getAttribute('data-mode')).toBe('needs');
    expect(view(el).getAttribute('data-filters')).toBe('');
    expect(el.querySelector('a[data-nav="inbox"]')!.getAttribute('aria-current')).toBe('page');
  });

  it('closes the drawer on Back', async () => {
    const el = mount('/flow/inbox', { route: '/flow/inbox' });
    await tick();
    act(el, 'drawer');
    expect(url()).toBe('/flow/inbox?item=wi_5');
    await back();
    expect(url()).toBe('/flow/inbox');
    expect(view(el).getAttribute('data-drawer')).toBe('');
  });

  it('opens the full detail from the queue and returns to it', async () => {
    const el = mount('/flow/inbox?assignee=me', { route: '/flow/inbox?assignee=me' });
    await tick();
    act(el, 'detail');
    expect(url()).toBe('/flow/work-items/wi_5');
    expect(view(el).getAttribute('data-view')).toBe('item');
    expect(view(el).getAttribute('data-back')).toBe('Action Queue');
    act(el, 'back');
    expect(url()).toBe('/flow/inbox?assignee=me');
    expect(view(el).getAttribute('data-view')).toBe('queue');
  });

  it.each(['', '?project_id=prj_1', '?instance_id=ins_1,ins_2'])('opens all boards without one workflow filter (%s)', async (q) => {
    const el = mount(`/flow/work-items${q}`, { route: `/flow/work-items${q}` });
    await tick();
    act(el, 'board');
    expect(url()).toBe('/flow/boards');
    expect(view(el).getAttribute('data-view')).toBe('boards');
  });

  it('opens the filtered workflow even when a project is filtered too', async () => {
    const route = '/flow/work-items?project_id=prj_1&instance_id=ins_4';
    const el = mount(route, { route });
    await tick();
    act(el, 'board');
    expect(url()).toBe('/flow/work-items?view=board&instance_id=ins_4');
    expect(view(el).getAttribute('data-project')).toBe('');
  });

  it('sets up a template under Boards and leaves for all boards', async () => {
    const el = mount('/forts/main/flow/boards/setup/purchases', { fort: 'main' });
    await tick();
    expect(view(el).getAttribute('data-view')).toBe('setup');
    expect(view(el).getAttribute('data-template')).toBe('purchases');
    expect(view(el).getAttribute('data-fort')).toBe('main');
    expect(view(el).getAttribute('data-href')).toBe('/forts/main/flow/boards');
    expect(el.querySelector('a[data-nav][aria-current="page"]')!.getAttribute('data-nav')).toBe('boards');
    act(el, 'leave');
    await tick();
    expect(url()).toBe('/forts/main/flow/boards');
    expect(view(el).getAttribute('data-view')).toBe('boards');
  });

  it('opens the started board in place of the setup page', async () => {
    const el = mount('/forts/main/flow/boards/setup/purchases', { fort: 'main' });
    await tick();
    push.mockClear();
    act(el, 'started');
    await tick();
    expect(url()).toBe('/forts/main/flow/work-items?view=board&instance_id=ins_new');
    expect(view(el).getAttribute('data-instance')).toBe('ins_new');
    expect(push).not.toHaveBeenCalled();
  });

  it('opens the boards page from the nav, syncs its search and opens a board', async () => {
    const el = mount('/forts/main/flow/inbox', { route: '/forts/main/flow/inbox', fort: 'main' });
    await tick();
    const current = () => el.querySelector('a[data-nav][aria-current="page"]')!.getAttribute('data-nav');
    nav(el, 'boards');
    expect(url()).toBe('/forts/main/flow/boards');
    expect(current()).toBe('boards');
    expect(view(el).getAttribute('data-href')).toBe('/forts/main/flow/work-items?view=board&instance_id=ins_7');
    act(el, 'search');
    expect(url()).toBe('/forts/main/flow/boards?q=clu');
    expect(replace).toHaveBeenCalledTimes(1);
    act(el, 'open');
    expect(url()).toBe('/forts/main/flow/work-items?view=board&instance_id=ins_7');
    expect(view(el).getAttribute('data-instance')).toBe('ins_7');
    expect(current()).toBe('boards');
    await back();
    expect(view(el).getAttribute('data-view')).toBe('boards');
    expect(view(el).getAttribute('data-query')).toBe('clu');
    nav(el, 'work-items');
    expect(current()).toBe('work-items');
  });

  it('opens the board of an item that came from a deep link', async () => {
    const el = mount('/flow/work-items/wi_7?project_id=prj_1', { route: '/flow/work-items/wi_7?project_id=prj_1' });
    await tick();
    act(el, 'board');
    expect(url()).toBe('/flow/work-items?view=board&instance_id=ins_8');
    expect(view(el).getAttribute('data-view')).toBe('workspace');
    expect(view(el).getAttribute('data-instance')).toBe('ins_8');
  });

  it.each(['&project_id=prj_1', ''])('opens the board of an instance from its /v1/refs URL (%s)', async (project) => {
    const route = `/flow/work-items?view=board&instance_id=ins_4${project}`;
    const el = mount(route, { route });
    await tick();
    expect(view(el).getAttribute('data-view')).toBe('workspace');
    expect(view(el).getAttribute('data-instance')).toBe('ins_4');
  });

  it('opens the board for the queue facets', async () => {
    const el = mount('/flow/work-items?instance_id=ins_4', { route: '/flow/work-items?instance_id=ins_4' });
    await tick();
    act(el, 'board');
    expect(url()).toBe('/flow/work-items?view=board&instance_id=ins_4');
    expect(view(el).getAttribute('data-view')).toBe('workspace');
    expect(view(el).getAttribute('data-instance')).toBe('ins_4');
    nav(el, 'work-items');
    expect(url()).toBe('/flow/work-items');
    expect(view(el).getAttribute('data-view')).toBe('queue');
  });

  it('applies workfort:deep-link events to the queue', async () => {
    const el = mount('/flow/projects', { route: '/flow/projects' });
    await tick();
    window.dispatchEvent(
      new CustomEvent('workfort:deep-link', { detail: { serviceRoute: '/flow', path: '/flow/inbox', search: '?action_kind=approval' } })
    );
    await tick();
    flush();
    expect(view(el).getAttribute('data-view')).toBe('queue');
    expect(view(el).getAttribute('data-filters')).toBe('action_kind=approval');
  });
});
