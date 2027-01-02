// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, describe, expect, it } from 'vitest';
import { KanbanView } from '../../src/components/views/kanban-view';
import type { WorkspaceViewProps } from '../../src/lib/view-registry';
import { orderedSteps, type Template } from '../../src/stores/templates';
import type { WorkItem } from '../../src/stores/work-items';
import type { Milestone } from '../../src/stores/milestones';
import { click, planningMilestones, planningTemplate, workItem } from '../helpers';

let dispose: (() => void) | undefined;
afterEach(() => dispose?.());

function mount(items: Record<string, unknown>[], over: Partial<WorkspaceViewProps> = {}) {
  const tpl = planningTemplate as unknown as Template;
  const opened: string[] = [];
  const el = document.createElement('div');
  dispose = render(
    () => (
      <KanbanView
        name="Cluster Migration"
        template={tpl}
        steps={orderedSteps(tpl)}
        transitions={tpl.transitions ?? []}
        items={items.map((i) => workItem(i)) as unknown as WorkItem[]}
        config={{}}
        openItem={(i) => opened.push(i.id)}
        {...over}
      />
    ),
    el
  );
  const lane = (id: string) => el.querySelector(`[data-lane="${id}"]`) as HTMLElement;
  const card = (id: string) => el.querySelector(`[data-item="${id}"]`) as HTMLElement;
  return { el, opened, lane, card };
}

describe('KanbanView', () => {
  it('is one named board with a headed column per step, the empty ones too', () => {
    const { el, lane, opened } = mount([{ id: 'wi_1', current_step_id: 'stp_doing' }]);
    const b = el.querySelector('void-board')!;
    expect(b.getAttribute('role')).toBe('group');
    expect(b.getAttribute('aria-label')).toBe('Cluster Migration');
    expect((b as HTMLElement).style.getPropertyValue('--void-board-height')).not.toBe('');
    expect(b.hasAttribute('tabindex')).toBe(false);
    const columns = Array.from(b.querySelectorAll('void-board-column'));
    expect(columns).toHaveLength(4);
    expect(columns.every((c) => c.firstElementChild!.tagName === 'VOID-BOARD-COLUMN-HEAD')).toBe(true);
    expect(columns.map((c) => c.querySelector('h2')!.textContent)).toEqual(['To Do', 'In Progress', 'Review', 'Done']);
    expect(columns.map((c) => c.querySelector('[data-lane-count]')!.textContent)).toEqual(['0', '1', '0', '0']);
    // An empty lane is as wide as the others.
    expect(lane('stp_todo').style.flexBasis).toBe('');
    click(el.querySelector('[data-item="wi_1"] button'));
    expect(opened).toEqual(['wi_1']);
  });

  it('draws a line between lanes, the empty ones too, and none under their names', () => {
    const b = mount([{ id: 'wi_1' }]).el.querySelector('void-board') as HTMLElement;
    const kinds = Array.from(b.children).map((c) => (c.hasAttribute('data-lane-separator') ? '|' : c.getAttribute('data-lane')));
    expect(kinds).toEqual(['stp_todo', '|', 'stp_doing', '|', 'stp_review', '|', 'stp_done']);
    const line = b.querySelector('[data-lane-separator]') as HTMLElement;
    expect(line.getAttribute('aria-hidden')).toBe('true');
    expect(line.style.inlineSize || line.getAttribute('style')).toContain('1px');
    expect(b.style.getPropertyValue('--void-board-gap')).toBe('16px');
    expect(b.style.getPropertyValue('--void-board-column-width')).toBe('16rem');
    expect(b.style.getPropertyValue('--void-board-column-head-rule')).toBe('none');
    // The board fills its height, so the lines reach the bottom of it.
    expect(b.getAttribute('style')).toContain('block-size');
  });

  it('starts every card title at the top of its card', () => {
    const { card } = mount([{ id: 'wi_1' }]);
    expect((card('wi_1').querySelector('void-card-header') as HTMLElement).getAttribute('style')).toContain('align-content: start');
  });

  it('can be scrolled by keyboard when it has no cards', () => {
    expect(mount([]).el.querySelector('void-board')!.getAttribute('tabindex')).toBe('0');
  });

  it('marks the edges that have lanes scrolled out of view', () => {
    const b = mount([{ id: 'wi_1' }]).el.querySelector('void-board') as HTMLElement;
    const scrollTo = (scrollLeft: number, scrollWidth = 1864) => {
      for (const [k, value] of Object.entries({ scrollLeft, scrollWidth, clientWidth: 1360 })) {
        Object.defineProperty(b, k, { configurable: true, value });
      }
      b.dispatchEvent(new Event('scroll'));
      flush();
      return b.getAttribute('data-more');
    };
    expect(b.hasAttribute('data-more')).toBe(false);
    expect(scrollTo(0)).toBe('end');
    expect(scrollTo(200)).toBe('start end');
    expect(scrollTo(504)).toBe('start');
    expect(scrollTo(0, 1360)).toBeNull();
  });

  it('marks gates only', () => {
    const { el, lane } = mount([]);
    expect(lane('stp_review').querySelector('void-badge')!.textContent).toBe('gate');
    expect(el.querySelectorAll('void-badge')).toHaveLength(1);
  });

  it('keeps cards to what matters', () => {
    const { card } = mount(
      [{ id: 'wi_1' }, { id: 'wi_2', priority: 'high', assigned_agent_id: 'agt_1' }, { id: 'wi_3' }],
      { blocked: new Map([['wi_3', 'Blocked by Move DB']]), ownerName: () => 'Infra Dev' }
    );
    expect(card('wi_1').textContent).toBe('Fix bug');
    expect(card('wi_1').querySelector('void-card-body')).toBeNull();
    expect(card('wi_2').querySelector('void-card-body')!.textContent).toBe('HighInfra Dev');
    expect(card('wi_3').querySelector('[data-cue="blocked"]')).not.toBeNull();
    // Keys a board asks for are always shown.
    dispose!();
    expect(mount([{ id: 'wi_1' }], { config: { card_fields: ['priority'] } }).card('wi_1').textContent).toContain('Normal');
  });

  it('colours only the priority: the milestone is grey text', () => {
    const { card } = mount([{ id: 'wi_1', priority: 'high', milestone_id: 'ms_a1' }, { id: 'wi_2', milestone_id: 'ms_a1' }], {
      planning: { milestones: planningMilestones as unknown as Milestone[], scope: 'all', place: async () => {} },
    });
    const m = card('wi_1').querySelector('[data-milestone="ms_a1"]')!;
    expect([m.tagName, m.getAttribute('data-void-type'), m.textContent]).toEqual(['SPAN', 'caption', '#1 GA']);
    expect(Array.from(card('wi_1').querySelectorAll('void-badge')).map((b) => b.textContent)).toEqual(['High']);
    expect(card('wi_2').querySelector('void-badge')).toBeNull();
  });

  it('has no cutline without an active milestone', () => {
    expect(mount([{ id: 'wi_1', current_step_id: 'stp_doing' }]).el.querySelector('[data-cue="below-cutline"]')).toBeNull();
  });

  it('starts collapsed_steps collapsed', () => {
    const { el, lane } = mount([{ id: 'wi_1' }, { id: 'wi_2', current_step_id: 'stp_done' }], { config: { collapsed_steps: ['done'] } });
    expect(el.querySelectorAll('[data-lane-toggle]')).toHaveLength(1);
    expect(lane('stp_done').querySelector('[data-item]')).toBeNull();
    expect(lane('stp_done').querySelector('[data-lane-count]')!.textContent).toBe('1');
    click(lane('stp_done').querySelector('[data-lane-toggle]'));
    expect(lane('stp_done').querySelector('[data-item="wi_2"]')).not.toBeNull();
  });
});

describe('KanbanView: blocked step', () => {
  it('says what an item there waits for, and leaves "Blocked" to the column', () => {
    const steps = [{ id: 'stp_ha_blocked', template_id: 'tpl_1', key: 'blocked', name: 'Blocked', type: 'task' as const, position: 0 }];
    const { card } = mount([{ id: 'wi_1', current_step_id: 'stp_ha_blocked' }], { steps, blockReason: (id) => (id === 'wi_1' ? 'The webhook URL' : '') });
    expect(card('wi_1').querySelector('[data-blocked-note]')!.textContent).toBe('The webhook URL');
    expect(card('wi_1').textContent).not.toContain('Blocked');
  });
});
