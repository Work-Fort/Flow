// SPDX-License-Identifier: Apache-2.0
// Timestamp formatting that follows the host shell's clock preference.
// Scope sets `window.__WORKFORT_HOUR_CYCLE__` ('h12' | 'h23') from the user's
// settings; without it the browser's locale default applies. Times are shown
// in the browser's local (system) time zone.

export type HourCycle = 'h12' | 'h23';

declare global {
  interface Window {
    __WORKFORT_HOUR_CYCLE__?: string;
  }
}

/** The shell's hour-cycle preference, or undefined for the locale default. */
export function hourCyclePreference(): HourCycle | undefined {
  const v = typeof window === 'undefined' ? undefined : window.__WORKFORT_HOUR_CYCLE__;
  return v === 'h12' || v === 'h23' ? v : undefined;
}

export interface FormatOptions {
  /** Overrides the shell preference (mainly for tests). */
  hourCycle?: HourCycle;
  /** IANA zone; defaults to the browser's local zone (mainly for tests). */
  timeZone?: string;
  locale?: string;
}

/**
 * Formats an ISO 8601 timestamp as a short local date and time. Returns the
 * input unchanged when it does not parse.
 */
export function formatDateTime(iso: string | null | undefined, opts: FormatOptions = {}): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const hourCycle = opts.hourCycle ?? hourCyclePreference();
  const fmt: Intl.DateTimeFormatOptions = {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
    timeZoneName: 'short',
  };
  if (hourCycle) fmt.hourCycle = hourCycle;
  if (opts.timeZone) fmt.timeZone = opts.timeZone;
  return new Intl.DateTimeFormat(opts.locale, fmt).format(d);
}

/** Whether two dates fall in different years in the zone shown. */
function otherYear(a: Date, b: Date, timeZone?: string): boolean {
  const year = (x: Date) => new Intl.DateTimeFormat('en', { year: 'numeric', timeZone }).format(x);
  return year(a) !== year(b);
}

/**
 * Formats an ISO 8601 timestamp as its day only, plus the year when it is not
 * the current one. Returns the input unchanged when it does not parse.
 */
export function formatShortDate(iso: string | null | undefined, opts: FormatOptions & { now?: Date } = {}): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const fmt: Intl.DateTimeFormatOptions = { month: 'short', day: 'numeric' };
  if (opts.timeZone) fmt.timeZone = opts.timeZone;
  if (otherYear(d, opts.now ?? new Date(), opts.timeZone)) fmt.year = 'numeric';
  return new Intl.DateTimeFormat(opts.locale, fmt).format(d);
}

/**
 * Formats an ISO 8601 timestamp compactly for dense tables: month, day and
 * time, plus the year when it is not the current one, without the zone.
 * Returns the input unchanged when it does not parse.
 */
export function formatShortDateTime(iso: string | null | undefined, opts: FormatOptions & { now?: Date } = {}): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const hourCycle = opts.hourCycle ?? hourCyclePreference();
  const fmt: Intl.DateTimeFormatOptions = { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' };
  if (opts.timeZone) fmt.timeZone = opts.timeZone;
  if (otherYear(d, opts.now ?? new Date(), opts.timeZone)) fmt.year = 'numeric';
  if (hourCycle) fmt.hourCycle = hourCycle;
  return new Intl.DateTimeFormat(opts.locale, fmt).format(d);
}
