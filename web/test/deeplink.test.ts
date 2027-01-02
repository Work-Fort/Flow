// SPDX-License-Identifier: Apache-2.0
import { describe, it, expect } from 'vitest';
import { formatFlowRoute, parseFlowRoute, parseDeepLinkEvent, type FlowNavigationTarget } from '../src/lib/deeplink';

describe('parseFlowRoute', () => {
  it('parses root and project routes with or without fort prefix', () => {
    expect(parseFlowRoute('/flow')).toEqual({ screen: 'inbox', filters: {} });
    expect(parseFlowRoute('/flow/projects')).toEqual({ screen: 'projects', projectId: undefined });
    expect(parseFlowRoute('/flow/projects/proj-1')).toEqual({ screen: 'projects', projectId: 'proj-1' });
    expect(parseFlowRoute('/forts/main/flow/projects/proj-2/work-items')).toEqual({
      screen: 'work-items',
      board: true,
      projectId: 'proj-2',
    });
  });

  it('round-trips the page that sets up a template', () => {
    const target: FlowNavigationTarget = { screen: 'boards', setupTemplate: 'tpl a/b' };
    expect(formatFlowRoute('/forts/main/flow', target)).toBe('/forts/main/flow/boards/setup/tpl%20a%2Fb');
    expect(parseFlowRoute('/forts/main/flow/boards/setup/tpl%20a%2Fb')).toEqual(target);
    expect(parseFlowRoute('/flow/boards/setup')).toEqual({ screen: 'boards' });
  });

  it('parses canonical /v1/refs work item URLs and instance filters', () => {
    expect(parseFlowRoute('/flow/work-items/wi_abc?project_id=prj_1')).toEqual({
      screen: 'work-items',
      projectId: 'prj_1',
      workItemId: 'wi_abc',
    });
    expect(parseFlowRoute('/flow/work-items?view=board&project_id=prj_1&instance_id=ins_9')).toEqual({
      screen: 'work-items',
      board: true,
      projectId: 'prj_1',
      instanceId: 'ins_9',
    });
    // The instance URL form of /v1/refs, with and without a project.
    expect(parseFlowRoute('/flow/work-items?view=board&instance_id=ins_9&project_id=prj_1')).toEqual({
      screen: 'work-items',
      board: true,
      projectId: 'prj_1',
      instanceId: 'ins_9',
    });
    expect(parseFlowRoute('/flow/work-items?view=board&instance_id=ins_9')).toEqual({
      screen: 'work-items',
      board: true,
      projectId: undefined,
      instanceId: 'ins_9',
    });
    // Without view=board the same facets filter the cross-project queue.
    expect(parseFlowRoute('/flow/work-items?project_id=prj_1&instance_id=ins_9')).toEqual({
      screen: 'work-items',
      filters: { project_id: 'prj_1', instance_id: 'ins_9' },
    });
  });

  it('parses work-items routes and query params', () => {
    expect(parseFlowRoute('/flow/work-items')).toEqual({ screen: 'work-items', filters: {} });
    expect(parseFlowRoute('/flow/work-items/wi-42?project_id=proj-9')).toEqual({
      screen: 'work-items',
      projectId: 'proj-9',
      workItemId: 'wi-42',
    });
    expect(parseFlowRoute('/forts/dev/flow/work-items?project=proj-3')).toEqual({
      screen: 'work-items',
      filters: { project_id: 'proj-3' },
    });
  });

  it('parses agents and audit routes', () => {
    expect(parseFlowRoute('/flow/agents')).toEqual({ screen: 'agents' });
    expect(parseFlowRoute('/forts/prod/flow/agents')).toEqual({ screen: 'agents' });
    expect(parseFlowRoute('/flow/audit')).toEqual({ screen: 'audit', projectId: undefined });
    expect(parseFlowRoute('/flow/audit?project_id=proj-7')).toEqual({ screen: 'audit', projectId: 'proj-7' });
  });

  it('parses the settings route', () => {
    expect(parseFlowRoute('/flow/settings')).toEqual({ screen: 'settings' });
    expect(parseFlowRoute('/forts/prod/flow/settings')).toEqual({ screen: 'settings' });
    expect(parseDeepLinkEvent({ serviceRoute: '/flow', path: '/flow/settings' })).toEqual({ screen: 'settings' });
  });

  it('returns null for non-flow or invalid routes', () => {
    expect(parseFlowRoute('')).toBeNull();
    expect(parseFlowRoute(undefined)).toBeNull();
    expect(parseFlowRoute('/hive/teams')).toBeNull();
    expect(parseFlowRoute('/flow/unknown')).toBeNull();
  });
});

describe('parseDeepLinkEvent', () => {
  it('ignores events targeting another serviceRoute', () => {
    expect(parseDeepLinkEvent({ serviceRoute: '/sharkfin', path: '/flow/agents' })).toBeNull();
  });

  it('parses path/search and rawRoute payloads', () => {
    expect(
      parseDeepLinkEvent({ serviceRoute: '/flow', path: '/flow/work-items/wi-7', search: '?project=p1' }),
    ).toEqual({
      screen: 'work-items',
      projectId: 'p1',
      workItemId: 'wi-7',
    });
    expect(parseDeepLinkEvent({ rawRoute: '/forts/main/flow/agents' })).toEqual({
      screen: 'agents',
    });
  });
});

describe('parseFlowRoute milestones', () => {
  it('parses the milestones screen, scope and milestone id', () => {
    expect(parseFlowRoute('/flow/milestones')).toEqual({ screen: 'milestones' });
    expect(parseFlowRoute('/forts/x/flow/milestones?scope_type=team&scope_id=t1')).toEqual({ screen: 'milestones', scopeType: 'team', scopeId: 't1' });
    expect(parseFlowRoute('/flow/milestones?scope_type=org')).toEqual({ screen: 'milestones', scopeType: 'org', scopeId: 'default' });
    expect(parseFlowRoute('/flow/milestones?project_id=prj_1')).toEqual({ screen: 'milestones', scopeType: 'project', scopeId: 'prj_1' });
    expect(parseFlowRoute('/flow/milestones/ms_1')).toEqual({ screen: 'milestones', milestoneId: 'ms_1' });
  });
});

describe('formatFlowRoute', () => {
  const targets: [FlowNavigationTarget, string][] = [
    [{ screen: 'projects' }, '/projects'],
    [{ screen: 'projects', projectId: 'prj 1' }, '/projects/prj%201'],
    [{ screen: 'projects', newProject: true }, '/projects/new'],
    [{ screen: 'projects', newProject: true, runId: 'run_1' }, '/projects/new?run=run_1'],
    [{ screen: 'inbox', filters: {} }, '/inbox'],
    [{ screen: 'inbox', filters: { action_kind: 'approval', sort: 'due_asc' } }, '/inbox?action_kind=approval&sort=due_asc'],
    [{ screen: 'inbox', filters: { assignee: 'me' }, drawerItemId: 'wi_7' }, '/inbox?assignee=me&item=wi_7'],
    [{ screen: 'work-items', filters: {} }, '/work-items'],
    [
      { screen: 'work-items', filters: { q: 'fix bug', assignee: 'unassigned', project_id: 'prj_1', priority: 'high', state: 'closed', offset: '25' } },
      '/work-items?q=fix+bug&assignee=unassigned&project_id=prj_1&priority=high&state=closed&offset=25',
    ],
    [{ screen: 'work-items', filters: { instance_id: 'ins_9', template_id: 'tpl_1' }, drawerItemId: 'wi_1' }, '/work-items?instance_id=ins_9&template_id=tpl_1&item=wi_1'],
    [{ screen: 'boards' }, '/boards'],
    [{ screen: 'boards', boardQuery: 'cluster migration' }, '/boards?q=cluster+migration'],
    [{ screen: 'work-items', board: true }, '/work-items?view=board'],
    [{ screen: 'work-items', board: true, projectId: 'prj_1' }, '/work-items?view=board&project_id=prj_1'],
    [{ screen: 'work-items', board: true, projectId: 'prj_1', instanceId: 'ins_9' }, '/work-items?view=board&project_id=prj_1&instance_id=ins_9'],
    [{ screen: 'work-items', board: true, instanceId: 'ins_9' }, '/work-items?view=board&instance_id=ins_9'],
    [{ screen: 'work-items', workItemId: 'wi_abc' }, '/work-items/wi_abc'],
    [{ screen: 'work-items', workItemId: 'wi/abc', projectId: 'prj_1' }, '/work-items/wi%2Fabc?project_id=prj_1'],
    [{ screen: 'milestones' }, '/milestones'],
    [{ screen: 'milestones', milestoneId: 'ms_1' }, '/milestones/ms_1'],
    [{ screen: 'milestones', scopeType: 'team', scopeId: 't1' }, '/milestones?scope_type=team&scope_id=t1'],
    [{ screen: 'milestones', scopeType: 'project', scopeId: 'prj_1' }, '/milestones?scope_type=project&scope_id=prj_1'],
    [{ screen: 'milestones', scopeType: 'org', scopeId: 'acme' }, '/milestones?scope_type=org&scope_id=acme'],
    [{ screen: 'agents' }, '/agents'],
    [{ screen: 'audit' }, '/audit'],
    [{ screen: 'settings' }, '/settings'],
    [{ screen: 'audit', projectId: 'prj_1' }, '/audit?project_id=prj_1'],
  ];

  it.each(['/flow', '/forts/main/flow'])('formats every screen under %s', (base) => {
    for (const [target, suffix] of targets) {
      expect(formatFlowRoute(base, target)).toBe(`${base}${suffix}`);
    }
  });

  it.each(['/flow', '/forts/main/flow'])('round-trips through parseFlowRoute under %s', (base) => {
    for (const [target] of targets) {
      const parsed = parseFlowRoute(formatFlowRoute(base, target));
      expect(parsed).not.toBeNull();
      // parseFlowRoute fills absent optional keys with undefined.
      const clean = Object.fromEntries(Object.entries(parsed!).filter(([, v]) => v !== undefined));
      expect(clean).toEqual(target);
    }
  });

  it('omits the default org scope', () => {
    expect(formatFlowRoute('/flow', { screen: 'milestones', scopeType: 'org', scopeId: 'default' })).toBe('/flow/milestones');
  });
});

describe('queue routes', () => {
  it('parses /flow/inbox facets, legacy aliases and the drawer item', () => {
    expect(parseFlowRoute('/forts/main/flow/inbox?assignee=me&action_kind=approval&item=wi_3')).toEqual({
      screen: 'inbox',
      filters: { assignee: 'me', action_kind: 'approval' },
      drawerItemId: 'wi_3',
    });
    expect(parseFlowRoute('/flow/work-items?instance=ins_1&q=%20crash%20&sort=priority_desc&offset=50')).toEqual({
      screen: 'work-items',
      filters: { instance_id: 'ins_1', q: 'crash', sort: 'priority_desc', offset: '50' },
    });
  });

  it('drops blank facets and ignores unknown params', () => {
    expect(parseFlowRoute('/flow/inbox?q=&assignee=&foo=bar')).toEqual({ screen: 'inbox', filters: {} });
  });

  it('keeps one-shot jump params out of the parsed target', () => {
    expect(parseFlowRoute('/flow/inbox?seq=4&priority=low')).toEqual({ screen: 'inbox', filters: { priority: 'low' } });
  });

  it('parses deep-link events for the inbox and work item detail', () => {
    expect(parseDeepLinkEvent({ serviceRoute: '/flow', path: '/flow/inbox', search: '?state=all' })).toEqual({
      screen: 'inbox',
      filters: { state: 'all' },
    });
    expect(parseDeepLinkEvent({ rawRoute: '/flow/work-items/wi_9?project_id=prj_2' })).toEqual({
      screen: 'work-items',
      projectId: 'prj_2',
      workItemId: 'wi_9',
    });
  });
});
