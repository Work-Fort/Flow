// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import {
  applyQuickFilter,
  quickFilter,
  actionBadge,
  buildSearchQuery,
  clearFacets,
  effectiveFilters,
  filterChips,
  pageOffset,
  setFacet,
} from '../src/lib/queue-filters';

const principals = [
  { kind: 'user', principal: 'sub-ada', username: 'ada', display_name: 'Ada Lovelace' },
  { kind: 'agent', principal: 'agt_1', username: 'flow-dev', display_name: '' },
];

describe('buildSearchQuery', () => {
  it('asks for the caller\'s items in needs mode', () => {
    expect(buildSearchQuery('needs', {})).toEqual({ needs_my_action: true, sort: 'due_asc', limit: 25 });
    expect(buildSearchQuery('needs', { sort: 'priority_desc' })).toMatchObject({ sort: 'priority_desc' });
  });

  it('looks as far ahead as it is told, in needs mode only', () => {
    expect(buildSearchQuery('needs', { due_within: 'all' }, 86400, 1)).toEqual({ needs_my_action: true, sort: 'due_asc', due_within: '86400s', limit: 1 });
    expect(buildSearchQuery('needs', { due_within: '86400s' }, null).due_within).toBeUndefined();
    expect(buildSearchQuery('all', { due_within: '86400s' }, 86400)).toEqual({ state: 'open', limit: 25 });
  });

  it('passes every facet through under its API name', () => {
    expect(
      buildSearchQuery('all', {
        q: 'crash',
        assignee: 'unassigned',
        project_id: 'prj_1',
        instance_id: 'ins_1',
        template_id: 'tpl_1',
        priority: 'high',
        state: 'closed',
        sort: 'due_asc',
        offset: '50',
      })
    ).toEqual({
      q: 'crash',
      assignee: 'unassigned',
      project_id: 'prj_1',
      instance_id: 'ins_1',
      template_id: 'tpl_1',
      priority: 'high',
      state: 'closed',
      sort: 'due_asc',
      limit: 25,
      offset: 50,
    });
  });

  it('only applies the action type in needs mode', () => {
    expect(buildSearchQuery('needs', { action_kind: 'approval' })).toEqual({ action_kind: 'approval', needs_my_action: true, sort: 'due_asc', limit: 25 });
    expect(buildSearchQuery('all', { action_kind: 'approval' })).toEqual({ state: 'open', limit: 25 });
    expect(effectiveFilters('all', { action_kind: 'assigned', priority: 'low' })).toEqual({ priority: 'low' });
  });

  it('ignores a bad offset', () => {
    expect(pageOffset({ offset: 'x' })).toBe(0);
    expect(pageOffset({ offset: '-5' })).toBe(0);
    expect(buildSearchQuery('all', { offset: 'nope' })).toEqual({ state: 'open', limit: 25 });
  });
});

describe('quick filter', () => {
  it('names what the queue shows', () => {
    expect(quickFilter('needs', { assignee: 'me' })).toBe('needs');
    expect(quickFilter('all', {})).toBe('open');
    expect(quickFilter('all', { state: 'open', assignee: 'me' })).toBe('mine');
    // "All open" would be wrong once closed items show too.
    expect(quickFilter('all', { state: 'all' })).toBeUndefined();
    expect(quickFilter('all', { state: 'closed', assignee: 'me' })).toBeUndefined();
  });

  it('lists only open items unless a state is picked', () => {
    expect(buildSearchQuery('all', {})).toMatchObject({ state: 'open' });
    expect(buildSearchQuery('all', { state: 'all' })).toMatchObject({ state: 'all' });
    expect(buildSearchQuery('all', { state: 'closed' })).toMatchObject({ state: 'closed' });
    expect(buildSearchQuery('needs', {}).state).toBeUndefined();
  });

  it('switches and keeps the other facets', () => {
    expect(applyQuickFilter('mine', { priority: 'high', state: 'closed', offset: '25' })).toEqual({ mode: 'all', filters: { priority: 'high', assignee: 'me' } });
    expect(applyQuickFilter('needs', { assignee: 'me' })).toEqual({ mode: 'needs', filters: {} });
    expect(applyQuickFilter('open', { assignee: 'agt_1' })).toEqual({ mode: 'all', filters: { assignee: 'agt_1' } });
  });

  it('has no chip for what the quick filter shows', () => {
    expect(filterChips('all', { assignee: 'me', state: 'open', priority: 'low' })).toEqual([{ key: 'priority', label: 'Priority: low' }]);
    expect(filterChips('all', { assignee: 'me', state: 'closed' }).map((c) => c.key)).toEqual(['assignee', 'state']);
  });
});

describe('setFacet', () => {
  it('sets, trims and clears a facet', () => {
    expect(setFacet({}, 'priority', ' high ')).toEqual({ priority: 'high' });
    expect(setFacet({ priority: 'high', q: 'x' }, 'priority', '')).toEqual({ q: 'x' });
    expect(setFacet({ priority: 'high' }, 'priority', undefined)).toEqual({});
  });

  it('returns to the first page when a facet changes, not when paging', () => {
    expect(setFacet({ offset: '50', q: 'a' }, 'q', 'b')).toEqual({ q: 'b' });
    expect(setFacet({ offset: '50', q: 'a' }, 'offset', '75')).toEqual({ q: 'a', offset: '75' });
  });

  it('does not mutate its input', () => {
    const f = { q: 'a' };
    setFacet(f, 'q', 'b');
    expect(f).toEqual({ q: 'a' });
  });
});

describe('clearFacets', () => {
  it('keeps how far ahead the queue looks', () => {
    expect(clearFacets({ q: 'a', priority: 'high', due_within: 'all' })).toEqual({ due_within: 'all' });
    expect(clearFacets({ q: 'a' })).toEqual({});
  });
});

describe('filterChips', () => {
  it('labels every active facet with resolved names, in URL order', () => {
    const chips = filterChips(
      'needs',
      { q: 'bug', assignee: 'sub-ada', project_id: 'prj_1', instance_id: 'ins_x', template_id: 'tpl_1', action_kind: 'approval', sort: 'priority_desc', due_within: '86400s', offset: '25' },
      {
        principals,
        projects: new Map([['prj_1', 'Flow']]),
        templates: new Map([['tpl_1', 'human-action']]),
      }
    );
    expect(chips).toEqual([
      { key: 'q', label: 'Search: bug' },
      { key: 'assignee', label: 'Assignee: Ada Lovelace' },
      { key: 'project_id', label: 'Project: Flow' },
      { key: 'instance_id', label: 'Workflow: ins_x' },
      { key: 'template_id', label: 'Template: human-action' },
      { key: 'action_kind', label: 'Action: Awaiting my approval' },
      { key: 'sort', label: 'Sort: Priority' },
    ]);
  });

  it('labels special and unknown assignees', () => {
    expect(filterChips('needs', { assignee: 'me' })).toEqual([{ key: 'assignee', label: 'Assignee: Me' }]);
    expect(filterChips('all', { assignee: 'unassigned' })).toEqual([{ key: 'assignee', label: 'Assignee: Unassigned' }]);
    expect(filterChips('all', { assignee: 'agt_1' }, { principals })).toEqual([{ key: 'assignee', label: 'Assignee: @flow-dev' }]);
    expect(filterChips('all', { assignee: 'ghost' }, { principals })).toEqual([{ key: 'assignee', label: 'Assignee: ghost' }]);
  });

  it('has no chip for a facet the mode ignores', () => {
    expect(filterChips('all', { action_kind: 'assigned' })).toEqual([]);
  });
});

describe('badges', () => {
  it('maps action kinds', () => {
    expect(actionBadge('assigned')).toEqual({ label: 'Assigned', color: 'info' });
    expect(actionBadge('approval')).toEqual({ label: 'Awaiting Approval', color: 'notice' });
    expect(actionBadge('both')?.label).toContain('Awaiting Approval');
    expect(actionBadge('')).toBeNull();
  });
});
