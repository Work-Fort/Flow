// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import {
  actionBadge,
  buildSearchQuery,
  effectiveFilters,
  filterChips,
  pageOffset,
  setFacet,
  toneColor,
} from '../src/lib/queue-filters';

const principals = [
  { kind: 'user', principal: 'sub-ada', username: 'ada', display_name: 'Ada Lovelace' },
  { kind: 'agent', principal: 'agt_1', username: 'flow-dev', display_name: '' },
];

describe('buildSearchQuery', () => {
  it('asks for the caller\'s items in needs mode', () => {
    expect(buildSearchQuery('needs', {})).toEqual({ needs_my_action: true, limit: 25 });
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
    expect(buildSearchQuery('needs', { action_kind: 'approval' })).toEqual({ action_kind: 'approval', needs_my_action: true, limit: 25 });
    expect(buildSearchQuery('all', { action_kind: 'approval' })).toEqual({ limit: 25 });
    expect(effectiveFilters('all', { action_kind: 'assigned', priority: 'low' })).toEqual({ priority: 'low' });
  });

  it('ignores a bad offset', () => {
    expect(pageOffset({ offset: 'x' })).toBe(0);
    expect(pageOffset({ offset: '-5' })).toBe(0);
    expect(buildSearchQuery('all', { offset: 'nope' })).toEqual({ limit: 25 });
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

describe('filterChips', () => {
  it('labels every active facet with resolved names, in URL order', () => {
    const chips = filterChips(
      'needs',
      { q: 'bug', assignee: 'sub-ada', project_id: 'prj_1', instance_id: 'ins_x', template_id: 'tpl_1', action_kind: 'approval', sort: 'due_asc', offset: '25' },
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
      { key: 'sort', label: 'Sort: Due soonest' },
    ]);
  });

  it('labels special and unknown assignees', () => {
    expect(filterChips('all', { assignee: 'me' })).toEqual([{ key: 'assignee', label: 'Assignee: Me' }]);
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

  it('maps step tones', () => {
    expect(toneColor('danger')).toBe('error');
    expect(toneColor('success')).toBe('success');
    expect(toneColor(undefined)).toBe('default');
  });
});
