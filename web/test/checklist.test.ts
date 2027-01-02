// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { checklistEntries, progressOf } from '../src/lib/checklist';

describe('checklistEntries', () => {
  it('reads the task lines of a text', () => {
    expect(checklistEntries('Done when:\n- [x] It opens\n  * [ ] It closes\n1. [X] It fits\n- a bullet')).toEqual([
      { text: 'It opens', done: true },
      { text: 'It closes', done: false },
      { text: 'It fits', done: true },
    ]);
  });

  it('reads lists of strings and objects, and skips what it cannot read', () => {
    expect(checklistEntries(['Sign', '[x] Order', ' ', 4, null, { text: 'Set up', done: true, note: ' Alice ' }, { text: 'Plan', done: 'yes', note: 1 }, { done: true }])).toEqual([
      { text: 'Sign', done: false },
      { text: 'Order', done: true },
      { text: 'Set up', done: true, note: 'Alice' },
      { text: 'Plan', done: false },
    ]);
    for (const v of [undefined, null, 3, {}, 'plain text']) expect(checklistEntries(v)).toEqual([]);
  });
});

describe('progressOf', () => {
  it('reads a percentage, a count, done and total, and a checklist', () => {
    expect(progressOf(40)).toEqual({ value: 40, max: 100, percent: true });
    expect(progressOf(3, 5)).toEqual({ value: 3, max: 5, percent: false });
    expect(progressOf({ done: 4, total: 7 })).toEqual({ value: 4, max: 7, percent: false });
    expect(progressOf(['[x] a', 'b'])).toEqual({ value: 1, max: 2, percent: false });
  });

  it('stays within its bounds, and is nothing without a total', () => {
    expect(progressOf(140)?.value).toBe(100);
    expect(progressOf({ done: -2, total: 7 })?.value).toBe(0);
    for (const v of [undefined, 'soon', [], NaN, { done: 1 }, { done: 0, total: 0 }]) expect(progressOf(v)).toBeUndefined();
  });
});
