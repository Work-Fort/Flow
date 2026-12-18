// SPDX-License-Identifier: Apache-2.0
import { describe, it, expect } from 'vitest';
import { formatFlowRoute, parseFlowRoute, parseDeepLinkEvent, type FlowNavigationTarget } from '../src/lib/deeplink';

describe('parseFlowRoute', () => {
  it('parses root and project routes with or without fort prefix', () => {
    expect(parseFlowRoute('/flow')).toEqual({ screen: 'projects', projectId: undefined });
    expect(parseFlowRoute('/flow/projects')).toEqual({ screen: 'projects', projectId: undefined });
    expect(parseFlowRoute('/flow/projects/proj-1')).toEqual({ screen: 'projects', projectId: 'proj-1' });
    expect(parseFlowRoute('/forts/main/flow/projects/proj-2/work-items')).toEqual({
      screen: 'work-items',
      projectId: 'proj-2',
    });
  });

  it('parses canonical /v1/refs work item URLs and instance filters', () => {
    expect(parseFlowRoute('/flow/work-items/wi_abc?project_id=prj_1')).toEqual({
      screen: 'work-items',
      projectId: 'prj_1',
      workItemId: 'wi_abc',
    });
    expect(parseFlowRoute('/flow/work-items?project_id=prj_1&instance_id=ins_9')).toEqual({
      screen: 'work-items',
      projectId: 'prj_1',
      workItemId: undefined,
      instanceId: 'ins_9',
    });
  });

  it('parses work-items routes and query params', () => {
    expect(parseFlowRoute('/flow/work-items')).toEqual({
      screen: 'work-items',
      projectId: undefined,
      workItemId: undefined,
    });
    expect(parseFlowRoute('/flow/work-items/wi-42?project_id=proj-9')).toEqual({
      screen: 'work-items',
      projectId: 'proj-9',
      workItemId: 'wi-42',
    });
    expect(parseFlowRoute('/forts/dev/flow/work-items?project=proj-3')).toEqual({
      screen: 'work-items',
      projectId: 'proj-3',
      workItemId: undefined,
    });
  });

  it('parses agents and audit routes', () => {
    expect(parseFlowRoute('/flow/agents')).toEqual({ screen: 'agents' });
    expect(parseFlowRoute('/forts/prod/flow/agents')).toEqual({ screen: 'agents' });
    expect(parseFlowRoute('/flow/audit')).toEqual({ screen: 'audit', projectId: undefined });
    expect(parseFlowRoute('/flow/audit?project_id=proj-7')).toEqual({ screen: 'audit', projectId: 'proj-7' });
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
    [{ screen: 'work-items' }, '/work-items'],
    [{ screen: 'work-items', projectId: 'prj_1' }, '/work-items?project_id=prj_1'],
    [{ screen: 'work-items', projectId: 'prj_1', instanceId: 'ins_9' }, '/work-items?project_id=prj_1&instance_id=ins_9'],
    [{ screen: 'work-items', instanceId: 'ins_9' }, '/work-items?instance_id=ins_9'],
    [{ screen: 'work-items', workItemId: 'wi_abc' }, '/work-items/wi_abc'],
    [{ screen: 'work-items', workItemId: 'wi/abc', projectId: 'prj_1' }, '/work-items/wi%2Fabc?project_id=prj_1'],
    [{ screen: 'milestones' }, '/milestones'],
    [{ screen: 'milestones', milestoneId: 'ms_1' }, '/milestones/ms_1'],
    [{ screen: 'milestones', scopeType: 'team', scopeId: 't1' }, '/milestones?scope_type=team&scope_id=t1'],
    [{ screen: 'milestones', scopeType: 'project', scopeId: 'prj_1' }, '/milestones?scope_type=project&scope_id=prj_1'],
    [{ screen: 'milestones', scopeType: 'org', scopeId: 'acme' }, '/milestones?scope_type=org&scope_id=acme'],
    [{ screen: 'agents' }, '/agents'],
    [{ screen: 'audit' }, '/audit'],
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
