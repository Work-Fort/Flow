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
 * the current one and the day of the week when asked for. Returns the input unchanged when it does not parse.
 */
export function formatShortDate(iso: string | null | undefined, opts: FormatOptions & { now?: Date; weekday?: boolean } = {}): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const fmt: Intl.DateTimeFormatOptions = { month: 'short', day: 'numeric' };
  if (opts.weekday) fmt.weekday = 'short';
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

/**
 * Formats when somebody was last seen, to follow "Last seen": "20 minutes ago"
 * within the hour, the day as a word and the time today and yesterday, and
 * the short date and time before that.
 */
export function formatLastSeen(d: Date, opts: FormatOptions & { now?: Date } = {}): string {
  const now = opts.now ?? new Date();
  const minutes = Math.floor((now.getTime() - d.getTime()) / 60_000);
  // Clocks differ a little, so a moment ahead is now too.
  if (minutes < 1 && minutes > -5) return 'just now';
  if (minutes >= 1 && minutes < 60) return new Intl.RelativeTimeFormat(opts.locale, { numeric: 'auto' }).format(-minutes, 'minute');
  return formatDayTime(d.toISOString(), opts);
}

/** The calendar day of `d` in the zone shown, as a count of days. */
export function dayNumber(d: Date, timeZone?: string): number {
  const parts = new Intl.DateTimeFormat('en', { year: 'numeric', month: 'numeric', day: 'numeric', timeZone }).formatToParts(d);
  const of = (type: string) => Number(parts.find((p) => p.type === type)?.value);
  return Date.UTC(of('year'), of('month') - 1, of('day')) / 86_400_000;
}

/** Whole days from `d` to `now` in the zone shown: 0 is today. */
function daysAgo(d: Date, now: Date, timeZone?: string): number {
  return dayNumber(now, timeZone) - dayNumber(d, timeZone);
}

/** The time of day only. */
export function formatTime(d: Date, opts: FormatOptions = {}): string {
  const hourCycle = opts.hourCycle ?? hourCyclePreference();
  return new Intl.DateTimeFormat(opts.locale, { hour: 'numeric', minute: '2-digit', timeZone: opts.timeZone, ...(hourCycle && { hourCycle }) }).format(d);
}

/**
 * Formats an ISO 8601 timestamp for the middle of a sentence: "today at 9:04
 * AM", "yesterday at 8:02 PM", and the short date and time before that.
 */
export function formatDayTime(iso: string, opts: FormatOptions & { now?: Date } = {}): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const days = daysAgo(d, opts.now ?? new Date(), opts.timeZone);
  if (days !== 0 && days !== 1) return formatShortDateTime(iso, opts);
  return `${new Intl.RelativeTimeFormat(opts.locale, { numeric: 'auto' }).format(-days, 'day')} at ${formatTime(d, opts)}`;
}

/** Formats when a message was sent: the time alone today, the short date and time before that. */
export function formatMessageTime(iso: string, opts: FormatOptions & { now?: Date } = {}): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return daysAgo(d, opts.now ?? new Date(), opts.timeZone) === 0 ? formatTime(d, opts) : formatShortDateTime(iso, opts);
}
