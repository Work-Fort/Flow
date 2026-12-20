// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  buildStack,
  isBelowCutlineStarted,
  isStartTransition,
  isStarted,
  itemHorizon,
  rankMove,
} from '../src/lib/planning';
import {
  fetchInstanceMilestones,
  milestoneLabel,
  moveId,
  sortMilestones,
  suggestKey,
  type Milestone,
} from '../src/stores/milestones';
import type { Template } from '../src/stores/templates';
import type { WorkItem } from '../src/stores/work-items';
import { instance, milestone, mockFetch, planningItems, planningMilestones, planningTemplate } from './helpers';

const ms = planningMilestones as unknown as Milestone[];
const tpl = planningTemplate as unknown as Template;
const items = () => planningItems() as unknown as WorkItem[];

afterEach(() => vi.unstubAllGlobals());

describe('buildStack', () => {
  it('orders active milestones, cutline, planned, unassigned, completed, icebox', () => {
    const extra = { ...items()[0], id: 'wi_done', milestone_id: 'ms_c1', horizon: 'completed' } as WorkItem;
    const s = buildStack([...items(), extra], ms);
    expect(s.map((x) => x.id)).toEqual(['ms_a1', 'ms_a2', 'cutline', 'ms_p1', 'unassigned', 'completed', 'icebox']);
    expect(s[0].items.map((i) => i.id)).toEqual(['wi_a1', 'wi_a1b']);
    expect(s.find((x) => x.id === 'icebox')!.items.map((i) => i.id)).toEqual(['wi_i1']);
  });

  it('sorts each group by rank and treats unknown milestones as unassigned', () => {
    const list = items();
    list[0].rank = 9999;
    const orphan = { ...list[4], id: 'wi_orphan', milestone_id: 'ms_gone', horizon: undefined } as WorkItem;
    const s = buildStack([...list, orphan], ms);
    expect(s[0].items.map((i) => i.id)).toEqual(['wi_a1b', 'wi_a1']);
    expect(s.find((x) => x.id === 'unassigned')!.items.map((i) => i.id)).toContain('wi_orphan');
    // Without completed items the completed band is omitted.
    expect(buildStack(items(), ms).some((x) => x.id === 'completed')).toBe(false);
  });

  it('keeps the cutline when there are no milestones', () => {
    expect(buildStack(items(), []).map((x) => x.id)).toEqual(['cutline', 'unassigned', 'icebox']);
  });
});

describe('cutline and icebox guard helpers', () => {
  it('derives the horizon when the listing did not set one', () => {
    const w = { ...items()[3], horizon: undefined } as WorkItem;
    expect(itemHorizon(w, ms)).toBe('planned');
    expect(itemHorizon({ ...w, bucket: 'icebox' }, ms)).toBe('icebox');
    expect(itemHorizon({ ...w, milestone_id: undefined }, ms)).toBe('unassigned');
  });

  it('treats non-first, non-terminal steps as started', () => {
    expect(isStarted(tpl, { current_step_id: 'stp_todo' })).toBe(false);
    expect(isStarted(tpl, { current_step_id: 'stp_doing' })).toBe(true);
    expect(isStarted(tpl, { current_step_id: 'stp_review' })).toBe(true);
    expect(isStarted(tpl, { current_step_id: 'stp_done' })).toBe(false);
  });

  it('flags started work below the active cutline only', () => {
    const [a1, , , p1, u1] = items();
    expect(isBelowCutlineStarted(tpl, a1, ms)).toBe(false);
    expect(isBelowCutlineStarted(tpl, p1, ms)).toBe(true);
    expect(isBelowCutlineStarted(tpl, u1, ms)).toBe(false); // not started
    expect(isBelowCutlineStarted(tpl, { ...u1, current_step_id: 'stp_review' }, ms)).toBe(true);
  });

  it('has no cutline to be below without an active milestone', () => {
    const started = { ...items()[4], current_step_id: 'stp_review' };
    expect(isBelowCutlineStarted(tpl, started, [])).toBe(false);
    expect(isBelowCutlineStarted(tpl, started, ms.filter((m) => m.status !== 'active'))).toBe(false);
  });

  it('recognises starting transitions by step key or the SDLC step id', () => {
    expect(isStartTransition(tpl, { to_step_id: 'stp_doing' })).toBe(true);
    expect(isStartTransition(tpl, { to_step_id: 'stp_review' })).toBe(false);
    expect(isStartTransition(null, { to_step_id: 'stp_df_in_progress' })).toBe(true);
  });

  it('builds neighbour placements for rank moves', () => {
    const g = items().slice(0, 2);
    expect(rankMove(g, g[1], -1)).toEqual({ before_item_id: 'wi_a1' });
    expect(rankMove(g, g[0], 1)).toEqual({ after_item_id: 'wi_a1b' });
    expect(rankMove(g, g[0], -1)).toBeNull();
  });
});

describe('milestones store helpers', () => {
  it('sorts active, planned, completed and labels active ranks', () => {
    const shuffled = [ms[3], ms[2], ms[1], ms[0]];
    expect(sortMilestones(shuffled).map((m) => m.id)).toEqual(['ms_a1', 'ms_a2', 'ms_p1', 'ms_c1']);
    expect(milestoneLabel(ms[1])).toBe('#2 Polish');
    expect(milestoneLabel(ms[2])).toBe('Next');
  });

  it('moves ids and suggests keys', () => {
    expect(moveId(['a', 'b', 'c'], 'c', -1)).toEqual(['a', 'c', 'b']);
    expect(moveId(['a', 'b'], 'a', -1)).toBeNull();
    expect(suggestKey('Beta 2 — Launch!')).toBe('beta-2-launch');
  });

  it('fetches project, team and org milestones and skips failing scopes', async () => {
    const calls = mockFetch((c) => {
      if (c.url === '/v1/milestones?scope_type=project&scope_id=prj_1') return { body: [milestone({ id: 'p', position: 2 })] };
      if (c.url === '/v1/milestones?scope_type=team&scope_id=team') return { status: 403, body: { detail: 'forbidden' } };
      if (c.url === '/v1/milestones?scope_type=org&scope_id=default') return { body: [milestone({ id: 'o', scope_type: 'org', scope_id: 'default' })] };
      return undefined;
    });
    const list = await fetchInstanceMilestones(instance);
    expect(list.map((m) => m.id)).toEqual(['o', 'p']);
    expect(calls).toHaveLength(3);
  });
});
