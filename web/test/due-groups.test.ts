// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { fromDueWithin, horizons, toDueWithin } from '../src/lib/badge-window';
import { dueDay, dueShort, dueText, dueTitle, endOfDay, groupByDue, readDue, today } from '../src/lib/due-groups';

// Friday 18:00 in New York, already Friday 23:00 in UTC.
const now = new Date('2027-01-01T23:00:00Z');
const ny = { now, timeZone: 'America/New_York', locale: 'en-US', hourCycle: 'h12' as const };
const utc = { ...ny, timeZone: 'UTC' };
const labels = (dues: string[], opts = ny) => groupByDue(dues.map((dueAt) => ({ dueAt })), opts).map((g) => [g.label, g.entries.length]);

describe('groupByDue', () => {
  it('goes from overdue through the days to no due date, whatever the order of the entries', () => {
    expect(
      labels(['', '2027-01-12T15:00:00Z', '2027-01-03T15:00:00Z', '2027-01-02T15:00:00Z', '2027-01-02T01:00:00Z', '2026-12-30T15:00:00Z', 'someday', '2027-01-01T22:00:00Z'])
    ).toEqual([['Overdue', 2], ['Today', 1], ['Tomorrow', 1], ['Sunday', 1], ['Jan 12', 1], ['No due date', 2]]);
  });

  it('takes the day from the zone of the viewer', () => {
    const due = ['2027-01-02T04:30:00Z'];
    expect(labels(due, ny)).toEqual([['Today', 1]]);
    expect(labels(due, utc)).toEqual([['Tomorrow', 1]]);
  });

  it('names the next six days, then shows the date, as today\'s name would come again', () => {
    expect(labels(['2027-01-07T15:00:00Z', '2027-01-08T15:00:00Z'])).toEqual([['Thursday', 1], ['Jan 8', 1]]);
  });

  it('keeps a day without a time on that day in every zone, until it is over', () => {
    expect(labels(['2026-12-31', '2027-01-01', '2027-01-02', '2027-01-03'], ny)).toEqual([['Overdue', 1], ['Today', 1], ['Tomorrow', 1], ['Sunday', 1]]);
    expect(labels(['2027-01-02'], { ...ny, timeZone: 'Pacific/Auckland' })).toEqual([['Today', 1]]);
  });

  it('keeps the order of the entries in a day', () => {
    const entries = [{ id: 'a', dueAt: '' }, { id: 'b', dueAt: '' }];
    expect(groupByDue(entries, ny)[0]!.entries.map((e) => e.id)).toEqual(['a', 'b']);
  });

  it('counts days, not hours, over a change of the clock', () => {
    // The clock goes forward on 14 March 2027 in New York.
    expect(readDue('2027-03-15T04:30:00Z', { ...ny, now: new Date('2027-03-14T05:30:00Z') })!.days).toBe(1);
  });
});

describe('due text', () => {
  it('is the time under a day, and the day when it is overdue', () => {
    const text = (due: string) => dueText(due, ny).replace(/\s/g, ' ');
    expect(text('2027-01-02T01:00:00Z')).toBe('8:00 PM');
    expect(text('2027-01-01T22:00:00Z')).toBe('5:00 PM');
    expect(text('2026-12-31T22:00:00Z')).toBe('Yesterday');
    expect(text('2026-12-25T22:00:00Z')).toBe('Dec 25, 2026');
    expect(text('2027-01-03')).toBe('Jan 3');
    expect(text('')).toBe('');
  });

  it('says "End of day" for the last minute of a day where the viewer is', () => {
    const due = '2027-01-04T04:59:00Z';
    expect(dueText(due, ny)).toBe('End of day');
    expect(dueText(due, { ...ny, hourCycle: 'h23' })).toBe('End of day');
    expect(dueTitle(due, ny)).toBe('Jan 3, End of day');
    expect(dueShort(due, ny)).toBe('Jan 3, End of day');
    expect(dueText(due, utc).replace(/\s/g, ' ')).toBe('4:59 AM');
    expect(dueShort(due, utc).replace(/\s/g, ' ')).toBe('Jan 4, 4:59 AM');
    expect(dueShort('2027-01-03', ny)).toBe('Jan 3');
    expect([due, '2027-01-03', '', 'someday'].map((v) => dueDay(v, ny))).toEqual(['Jan 3', 'Jan 3', '', '']);
    expect(['', 'someday'].map((v) => dueShort(v, ny))).toEqual(['', 'someday']);
  });

  it('has no time in the title of a day without one', () => {
    expect(dueTitle('2027-01-03', ny)).toBe('Jan 3');
    expect(dueTitle('2027-01-03T15:00:00Z', ny)).toContain('10:00');
  });
});

describe('picked days', () => {
  it('end where the viewer is', () => {
    const due = new Date(endOfDay('2027-02-28'));
    expect([due.getFullYear(), due.getMonth(), due.getDate(), due.getHours(), due.getMinutes()]).toEqual([2027, 1, 28, 23, 59]);
    expect(today(new Date(2027, 0, 5, 23, 59))).toBe('2027-01-05');
  });
});

describe('due_within', () => {
  it('round-trips, and ignores what it can\'t read', () => {
    for (const w of [0, 86400, 0.5, null]) expect(fromDueWithin(toDueWithin(w))).toBe(w);
    expect([undefined, '', '24h', '-1s', 'x'].map(fromDueWithin)).toEqual(Array(5).fill(undefined));
  });

  it('keeps windows that are no preset in their place', () => {
    expect(horizons(3600, 432000).map((h) => h.label)).toEqual(['1 hour', '24 hours', '3 days', '5 days', 'Week', 'Month', 'All']);
    expect(horizons(null, undefined, 86400)).toHaveLength(5);
  });
});
