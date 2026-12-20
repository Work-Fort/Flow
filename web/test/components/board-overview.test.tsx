// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it } from 'vitest';
import { BoardOverview } from '../../src/components/board-overview';
import type { ActiveItem, BlockedItem, Board } from '../../src/stores/boards';
import { board, click } from '../helpers';

let dispose: (() => void) | undefined;
afterEach(() => dispose?.());

const blockedItem = (id: string, over: Partial<BlockedItem> = {}): BlockedItem => ({
  id, title: `Title ${id}`, step_id: 'stp_queued', blockers: [], hidden_blocker: false, ...over,
});
const activeItem = (id: string, owner?: string): ActiveItem => ({
  id, title: `Title ${id}`, step_id: 'stp_in_progress', assigned_agent_id: owner,
});

function mount(blocked: BlockedItem[], active: ActiveItem[]) {
  const opened: string[] = [];
  const el = document.createElement('div');
  dispose = render(
    () => (
      <BoardOverview
        board={board({ overview: { blocked, active } }) as Board}
        ownerName={(id) => ({ agt_1: 'Infra Dev' })[id] ?? id}
        itemHref={(i) => `/flow/work-items/${i.id}`}
        onOpenItem={(id) => opened.push(id)}
      />
    ),
    el
  );
  const rows = (name: string) => Array.from(el.querySelectorAll(`[data-overview="${name}"]`)).map((r) => r.textContent);
  return { el, opened, rows };
}

describe('BoardOverview', () => {
  it('shows the progress and the items per step', () => {
    const { el } = mount([], []);
    expect(el.querySelector('[data-progress]')!.textContent).toContain('2/5 done');
    expect(el.querySelector('[data-step-counts]')!.textContent).toBe('Queued 2 · In Progress 1 · Done 2 · Declined or Superseded 1');
    expect(el.querySelector('[data-overview]')).toBeNull();
  });

  it('names a blocked item and its blockers, and opens either', () => {
    const blockers = [{ id: 'wi_b', title: 'Move DB', instance_id: 'ins_1' }, { id: 'wi_c', title: 'Buy disks', instance_id: 'ins_2' }];
    const { el, rows, opened } = mount([blockedItem('wi_a', { blockers })], []);
    expect(rows('blocked')).toEqual(['Blocked Title wi_a by Move DB, Buy disks']);
    const links = el.querySelectorAll('[data-overview="blocked"] a');
    expect(links[2].getAttribute('href')).toBe('/flow/work-items/wi_c');
    click(links[0]);
    click(links[2]);
    expect(opened).toEqual(['wi_a', 'wi_c']);
  });

  it('does not name a blocker the viewer cannot read', () => {
    const { el, rows } = mount(
      [
        blockedItem('wi_a', { hidden_blocker: true }),
        blockedItem('wi_b', { hidden_blocker: true, blockers: [{ id: 'wi_c', title: 'Move DB', instance_id: 'ins_1' }] }),
      ],
      []
    );
    expect(rows('blocked')).toEqual(["Blocked Title wi_a by an item you can't see", "Blocked Title wi_b by Move DB and an item you can't see"]);
    expect(el.querySelectorAll('[data-overview="blocked"]')[0].querySelectorAll('a')).toHaveLength(1);
  });

  it('shows who holds the items in progress and which have no owner', () => {
    const { rows } = mount([], [activeItem('wi_1', 'agt_1'), activeItem('wi_2'), activeItem('wi_3', 'bob'), activeItem('wi_4', 'bob')]);
    expect(rows('owners')).toEqual(['Infra Dev on Title wi_1', 'bob has 2 items in progress']);
    expect(rows('unowned')).toEqual(['No owner Title wi_2']);
  });

  it('folds long lists', () => {
    const { el, rows } = mount(['wi_1', 'wi_2', 'wi_3', 'wi_4', 'wi_5'].map((id) => blockedItem(id, { hidden_blocker: true })), []);
    expect(rows('blocked')).toHaveLength(3);
    const more = el.querySelector('[data-more="blocked"]')!;
    expect(more.textContent).toBe('2 more blocked');
    click(more);
    expect(rows('blocked')).toHaveLength(5);
    expect(more.textContent).toBe('Show fewer');
  });
});
