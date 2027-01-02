// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it } from 'vitest';
import { formatDateTime, formatDayTime, formatMessageTime, formatShortDate, formatShortDateTime, hourCyclePreference } from '../src/lib/datetime';

const iso = '2026-12-24T14:05:00Z';

afterEach(() => {
  delete window.__WORKFORT_HOUR_CYCLE__;
});

describe('formatDateTime', () => {
  it('uses a 12-hour clock for h12', () => {
    window.__WORKFORT_HOUR_CYCLE__ = 'h12';
    const s = formatDateTime(iso, { timeZone: 'UTC', locale: 'en-US' });
    expect(s).toMatch(/2:05\sPM/);
    expect(s).toContain('Dec 24, 2026');
  });

  it('uses a 24-hour clock for h23', () => {
    window.__WORKFORT_HOUR_CYCLE__ = 'h23';
    const s = formatDateTime(iso, { timeZone: 'UTC', locale: 'en-US' });
    expect(s).toContain('14:05');
    expect(s).not.toMatch(/AM|PM/);
  });

  it('falls back to the locale default when unset or unknown', () => {
    expect(hourCyclePreference()).toBeUndefined();
    expect(formatDateTime(iso, { timeZone: 'UTC', locale: 'en-US' })).toMatch(/2:05\sPM/);
    // No hourCycle option at all: whatever the locale picks.
    const native = new Intl.DateTimeFormat('en-US', { timeZone: 'UTC', hour: 'numeric', minute: '2-digit' }).format(new Date(iso));
    expect(formatDateTime(iso, { timeZone: 'UTC', locale: 'en-US' })).toContain(native);
    window.__WORKFORT_HOUR_CYCLE__ = 'h99';
    expect(hourCyclePreference()).toBeUndefined();
  });

  it('converts to the requested (local) time zone', () => {
    expect(formatDateTime(iso, { timeZone: 'America/New_York', locale: 'en-US', hourCycle: 'h23' })).toContain('09:05');
  });

  it('passes unparseable and empty input through', () => {
    expect(formatDateTime('soon')).toBe('soon');
    expect(formatDateTime(undefined)).toBe('');
  });
});

describe('formatShortDateTime', () => {
  const opts = { timeZone: 'UTC', locale: 'en-US', hourCycle: 'h23' as const, now: new Date('2026-12-19T00:00:00Z') };

  it('drops the zone and the current year', () => {
    expect(formatShortDateTime('2026-12-20T17:05:00Z', opts)).toBe('Dec 20, 17:05');
  });

  it('keeps another year', () => {
    expect(formatShortDateTime('2027-01-02T08:00:00Z', opts)).toBe('Jan 2, 2027, 08:00');
  });

  it('passes unparseable and empty input through', () => {
    expect(formatShortDateTime('soon', opts)).toBe('soon');
    expect(formatShortDateTime(undefined, opts)).toBe('');
  });
});

describe('formatShortDate', () => {
  const opts = { timeZone: 'UTC', locale: 'en-US', now: new Date('2026-12-19T00:00:00Z') };

  it('shows only the day, with the year when it is another one', () => {
    expect(formatShortDate('2026-12-20T17:05:00Z', opts)).toBe('Dec 20');
    expect(formatShortDate('2027-01-08T08:00:00Z', opts)).toBe('Jan 8, 2027');
  });

  it('takes the day of the zone shown', () => {
    expect(formatShortDate('2026-12-20T02:00:00Z', { ...opts, timeZone: 'America/New_York' })).toBe('Dec 19');
  });

  it('passes unparseable and empty input through', () => {
    expect(formatShortDate('soon', opts)).toBe('soon');
    expect(formatShortDate('2026-12-20', { ...opts, timeZone: 'UTC', weekday: true })).toBe('Sun, Dec 20');
    expect(formatShortDate(undefined, opts)).toBe('');
  });
});

describe('times in a discussion', () => {
  const opts = { timeZone: 'UTC', locale: 'en-US', hourCycle: 'h12' as const, now: new Date('2026-12-24T20:00:00Z') };

  it('names today and yesterday in a sentence', () => {
    expect(formatDayTime(iso, opts)).toMatch(/^today at 2:05\sPM$/);
    expect(formatDayTime('2026-12-23T23:59:00Z', opts)).toMatch(/^yesterday at 11:59\sPM$/);
    expect(formatDayTime('2026-12-20T14:05:00Z', opts)).toBe(formatShortDateTime('2026-12-20T14:05:00Z', opts));
    expect(formatDayTime('soon', opts)).toBe('soon');
  });

  it('shows the time alone for a message of today', () => {
    expect(formatMessageTime(iso, opts)).toMatch(/^2:05\sPM$/);
    expect(formatMessageTime('2026-12-23T14:05:00Z', opts)).toBe(formatShortDateTime('2026-12-23T14:05:00Z', opts));
  });
});
