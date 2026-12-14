// SPDX-License-Identifier: Apache-2.0
import { render } from 'solid-js/web';
import { describe, expect, it } from 'vitest';
import { SwimlaneBoard } from '../../src/components/primitives/swimlane-board';
import { click } from '../helpers';

describe('SwimlaneBoard', () => {
  it('renders lanes in order with counts and honors collapsed lanes', () => {
    const el = document.createElement('div');
    const items = [
      { id: '1', lane: 'a', t: 'One' },
      { id: '2', lane: 'b', t: 'Two' },
      { id: '3', lane: 'b', t: 'Three' },
      { id: '4', lane: 'zzz', t: 'Orphan' },
    ];
    render(
      () => (
        <SwimlaneBoard
          lanes={[
            { id: 'a', label: 'A' },
            { id: 'b', label: 'B', collapsed: true },
          ]}
          items={items}
          laneOf={(i) => i.lane}
          renderCard={(i) => <span>{i.t}</span>}
        />
      ),
      el
    );
    const lanes = el.querySelectorAll('[data-lane]');
    expect(Array.from(lanes).map((l) => l.getAttribute('data-lane'))).toEqual(['a', 'b']);
    expect(lanes[0].querySelector('.swimlane-lane-count')!.textContent).toBe('1');
    expect(lanes[1].querySelector('.swimlane-lane-count')!.textContent).toBe('2');
    expect(el.textContent).toContain('One');
    expect(el.textContent).not.toContain('Two');
    expect(el.textContent).not.toContain('Orphan');

    click(lanes[1].querySelector('.swimlane-lane-toggle'));
    expect(el.textContent).toContain('Two');
    expect(el.textContent).toContain('Three');
  });
});
