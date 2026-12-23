// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import {
  buildBoard,
  groupItems,
  itemOrigin,
  lifecycleStage,
  originLabel,
  sortByPriority,
  spansProjects,
  type ItemOrigin,
} from '../src/lib/milestone-board';
import type { Instance } from '../src/stores/instances';
import type { Template } from '../src/stores/templates';
import type { WorkItem } from '../src/stores/work-items';
import { instance, planningTemplate, workItem } from './helpers';

const item = (over: Record<string, unknown>) => workItem(over) as unknown as WorkItem;
const ids = (list: WorkItem[]) => list.map((i) => i.id);
const sdlc = planningTemplate as unknown as Template;
const step = (id: string, name: string, position: number, type = 'task') => ({ id, template_id: 'tpl_infra', key: id, name, type, position });
const infra = {
  ...sdlc,
  id: 'tpl_infra',
  steps: [step('requested', 'Requested', 0, 'gate'), step('preview', 'Preview deploy', 1), step('verifying', 'Verifying', 2), step('live', 'Live', 3)],
  transitions: [
    { from_step_id: 'requested', to_step_id: 'preview' },
    { from_step_id: 'preview', to_step_id: 'verifying' },
    { from_step_id: 'verifying', to_step_id: 'live' },
  ],
} as unknown as Template;

describe('sortByPriority', () => {
  it('orders by priority, then milestone rank, then item rank', () => {
    const list = [
      item({ id: 'low', priority: 'low', milestone_id: 'm1', rank: 1 }),
      item({ id: 'n2', milestone_id: 'm2', rank: 1 }),
      item({ id: 'n1b', milestone_id: 'm1', rank: 9 }),
      item({ id: 'n1a', milestone_id: 'm1', rank: 3 }),
      item({ id: 'stray', milestone_id: 'other', rank: 0 }),
      item({ id: 'high', priority: 'high', milestone_id: 'm2', rank: 5 }),
      item({ id: 'crit', priority: 'critical', milestone_id: 'm2', rank: 9 }),
    ];
    expect(ids(sortByPriority(list, ['m1', 'm2']))).toEqual(['crit', 'high', 'n1a', 'n1b', 'n2', 'stray', 'low']);
    expect(list[0].id).toBe('low');
  });
});

describe('lifecycleStage', () => {
  it('maps the steps of any template to four stages', () => {
    expect(['stp_todo', 'stp_doing', 'stp_review', 'stp_done'].map((s) => lifecycleStage(sdlc, s))).toEqual(['not_started', 'in_progress', 'review', 'done']);
    // The first step stays "not started" even as a gate; "preview" is no review.
    expect(['requested', 'preview', 'verifying', 'live'].map((s) => lifecycleStage(infra, s))).toEqual(['not_started', 'in_progress', 'review', 'done']);
  });

  it.each(['local_review', 'awaiting_approval', 'verifying', 'github_pr_open', 'pr-open'])('treats %s as review', (key) => {
    const t = { ...sdlc, steps: sdlc.steps!.map((s) => (s.id === 'stp_doing' ? { ...s, key, name: 'X' } : s)) };
    expect(lifecycleStage(t, 'stp_doing')).toBe('review');
  });

  it('never calls an unknown step done', () => {
    expect(lifecycleStage(sdlc, 'stp_gone')).toBe('in_progress');
    expect(lifecycleStage(undefined, 'stp_todo')).toBe('in_progress');
  });
});

describe('buildBoard', () => {
  const templateOf = (i: WorkItem) => ({ ins_1: sdlc, ins_2: sdlc, ins_infra: infra })[i.instance_id];
  const lanes = (list: WorkItem[]) => {
    const b = buildBoard(list, templateOf);
    return { lifecycle: b.lifecycle, lanes: b.lanes.map((l) => [l.id, ids(b.items.get(l.id)!)]) };
  };

  it('uses the ordered steps when every item follows one template', () => {
    expect(lanes([item({ id: 'a', current_step_id: 'stp_done' }), item({ id: 'b', instance_id: 'ins_2' })])).toEqual({
      lifecycle: false,
      lanes: [['stp_todo', ['b']], ['stp_doing', []], ['stp_review', []], ['stp_done', ['a']]],
    });
  });

  it('uses the lifecycle stages across templates', () => {
    expect(
      lanes([
        item({ id: 'a', current_step_id: 'stp_review' }),
        item({ id: 'b', instance_id: 'ins_infra', current_step_id: 'verifying' }),
        item({ id: 'c', instance_id: 'ins_infra', current_step_id: 'live' }),
        item({ id: 'd' }),
      ])
    ).toEqual({ lifecycle: true, lanes: [['not_started', ['d']], ['in_progress', []], ['review', ['a', 'b']], ['done', ['c']]] });
  });

  it('leaves no item out when its step or template is unknown', () => {
    expect(lanes([item({ id: 'a' }), item({ id: 'b', current_step_id: 'stp_gone' })]).lanes).toContainEqual(['in_progress', ['b']]);
    expect(lanes([item({ id: 'a', instance_id: 'ins_x' })]).lanes).toContainEqual(['in_progress', ['a']]);
  });
});

describe('origins and groups', () => {
  const instances = new Map(
    [
      { ...instance, id: 'ins_f', name: 'flow-sdlc', project_id: 'p_wf' },
      { ...instance, id: 'ins_s', name: 'scope-sdlc', project_id: 'p_wf' },
      { ...instance, id: 'ins_o', name: 'infrastructure-ops', project_id: 'p_inf' },
      { ...instance, id: 'ins_n', name: 'adhoc', project_id: undefined },
    ].map((i) => [i.id, i as unknown as Instance])
  );
  const names: Record<string, string> = { p_wf: 'workfort', p_inf: 'infrastructure' };
  const originOf = (i: WorkItem): ItemOrigin => itemOrigin(i, instances, (id) => names[id]);
  const list = ['ins_s', 'ins_n', 'ins_f', 'ins_o', 'ins_s'].map((instance_id, n) => item({ id: `w${n}`, instance_id }));

  it('names the project only when several are involved', () => {
    expect(originLabel(originOf(list[0]), true)).toBe('workfort · scope-sdlc');
    expect(originLabel(originOf(list[0]), false)).toBe('scope-sdlc');
    expect(spansProjects(list, originOf)).toBe(true);
    expect(spansProjects([list[0], list[2]], originOf)).toBe(false);
  });

  it('groups by workflow', () => {
    expect(groupItems(list, 'workflow', originOf).map((g) => [g.title, g.project, ids(g.items)])).toEqual([
      ['adhoc', 'No project', ['w1']],
      ['flow-sdlc', 'workfort', ['w2']],
      ['infrastructure-ops', 'infrastructure', ['w3']],
      ['scope-sdlc', 'workfort', ['w0', 'w4']],
    ]);
  });

  it('groups by project, items without one last', () => {
    expect(groupItems(list, 'project', originOf).map((g) => [g.title, ids(g.items)])).toEqual([
      ['infrastructure', ['w3']],
      ['workfort', ['w0', 'w2', 'w4']],
      ['No project', ['w1']],
    ]);
  });
});
