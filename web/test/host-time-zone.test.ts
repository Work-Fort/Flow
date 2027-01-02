// SPDX-License-Identifier: Apache-2.0
import { createRoot, createRenderEffect, flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { dayNumber, formatDateTime, formatMessageTime, formatShortDate, formatShortDateTime, formatTime } from '../src/lib/datetime';
import { dueText, endOfDay, groupByDue, readDue, today } from '../src/lib/due-groups';
import { zonedLocaleString } from '../src/lib/host-time-zone';

// 23:34 on 1 January at UTC-6, but 22:34 by rules that still have Alberta on UTC-7 in winter.
const iso = '2027-01-02T05:34:00Z';
const d = new Date(iso);
const en = { locale: 'en-US', hourCycle: 'h23' as const };
const now = new Date('2027-01-02T05:50:00Z');
const day = (s: string) => Date.parse(s) / 86_400_000;

afterEach(() => {
  delete window.__WORKFORT_TIME_ZONE__;
  delete window.__WORKFORT_TIME_ZONE_OFFSETS__;
});

describe('with the offsets of the host', () => {
  beforeEach(() => {
    window.__WORKFORT_TIME_ZONE__ = 'America/Edmonton';
    window.__WORKFORT_TIME_ZONE_OFFSETS__ = [
      { fromUtcMs: Date.parse('2025-11-02T08:00:00Z'), offsetMinutes: -420 },
      { fromUtcMs: Date.parse('2026-03-08T09:00:00Z'), offsetMinutes: -360 },
    ];
  });

  it('formats every time at UTC-6', () => {
    expect(formatDateTime(iso, en)).toBe('Jan 1, 2027, 23:34 GMT-6');
    expect(formatTime(d, en)).toBe('23:34');
    expect(formatShortDateTime(iso, { ...en, now })).toBe('Jan 1, 23:34');
    expect(formatShortDate(iso, { ...en, now })).toBe('Jan 1');
    expect(formatMessageTime(iso, { ...en, now })).toBe('23:34');
    expect(zonedLocaleString(d)).toMatch(/34:00/);
  });

  it('counts days at UTC-6', () => {
    expect(dayNumber(d)).toBe(day('2027-01-01'));
    // 00:30 at UTC-6, which is still the day before at UTC-7.
    expect(dayNumber(new Date('2027-01-02T06:30:00Z'))).toBe(day('2027-01-02'));
    expect(formatMessageTime(iso, { ...en, now: new Date('2027-01-02T06:30:00Z') })).toBe('Jan 1, 23:34');
  });

  it('takes the offset of the moment shown, and the first one for earlier times', () => {
    expect(formatDateTime('2026-01-02T05:34:00Z', en)).toBe('Jan 1, 2026, 22:34 GMT-7');
    expect(formatDateTime('2020-07-02T05:34:00Z', en)).toBe('Jul 1, 2020, 22:34 GMT-7');
  });

  it('gives way to a zone that is asked for', () => {
    expect(formatDateTime(iso, { ...en, timeZone: 'UTC' })).toBe('Jan 2, 2027, 05:34 UTC');
  });

  it('groups due times by the host\'s day, and ends a picked day at its last minute there', () => {
    expect(endOfDay('2027-01-01')).toBe('2027-01-02T05:59:00.000Z');
    expect(endOfDay('2026-01-01')).toBe('2026-01-02T06:59:00.000Z');
    expect(today(now)).toBe('2027-01-01');
    expect(dueText('2027-01-02T05:59:00Z', { ...en, now })).toBe('End of day');
    expect(readDue('2027-01-02T06:30:00Z', { now })!.days).toBe(1);
    // Midnight on Monday at UTC-6.
    expect(groupByDue([{ dueAt: '2027-01-04T06:00:00Z' }], { ...en, now })[0]!.label).toBe('Monday');
    expect(readDue('2027-01-01', { now })!.days).toBe(0);
  });
});

it('formats offsets that are not whole hours', () => {
  window.__WORKFORT_TIME_ZONE_OFFSETS__ = [{ fromUtcMs: 0, offsetMinutes: 330 }];
  expect(formatDateTime(iso, en)).toBe('Jan 2, 2027, 11:04 GMT+5:30');
});

it('uses the single zone without a valid list of offsets', () => {
  window.__WORKFORT_TIME_ZONE__ = 'Etc/GMT+6';
  const invalid: unknown[] = [undefined, [], 'x', [null], [{ fromUtcMs: 0, offsetMinutes: 5000 }], [{ fromUtcMs: 9, offsetMinutes: 0 }, { fromUtcMs: 1, offsetMinutes: 0 }]];
  for (const list of invalid) {
    window.__WORKFORT_TIME_ZONE_OFFSETS__ = list as typeof window.__WORKFORT_TIME_ZONE_OFFSETS__;
    expect(formatTime(d, en)).toBe('23:34');
    expect(endOfDay('2027-01-01')).toBe('2027-01-02T05:59:00.000Z');
  }
});

it('ends a picked day in a named zone on either side of a clock change', () => {
  window.__WORKFORT_TIME_ZONE__ = 'America/New_York';
  expect(endOfDay('2027-03-13')).toBe('2027-03-14T04:59:00.000Z');
  expect(endOfDay('2027-03-14')).toBe('2027-03-15T03:59:00.000Z');
});

it('uses the browser\'s zone without a usable host zone', () => {
  const native = new Intl.DateTimeFormat('en-US', { hour: 'numeric', minute: '2-digit', hourCycle: 'h23' }).format(d);
  expect(formatTime(d, en)).toBe(native);
  window.__WORKFORT_TIME_ZONE__ = 'Mars/Olympus';
  expect(formatTime(d, en)).toBe(native);
  expect(zonedLocaleString(d)).toBe(d.toLocaleString());
});

it('formats again when the host\'s zone changes', () => {
  window.__WORKFORT_TIME_ZONE_OFFSETS__ = [{ fromUtcMs: 0, offsetMinutes: -420 }];
  const shown: string[] = [];
  const dispose = createRoot((dispose) => {
    createRenderEffect(() => formatTime(d, en), (s) => void shown.push(s));
    return dispose;
  });
  flush();
  window.__WORKFORT_TIME_ZONE_OFFSETS__ = [{ fromUtcMs: 0, offsetMinutes: -360 }];
  window.dispatchEvent(new CustomEvent('workfort:time-zone', { detail: {} }));
  flush();
  dispose();
  expect(shown).toEqual(['22:34', '23:34']);
});
