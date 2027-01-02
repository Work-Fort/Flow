// SPDX-License-Identifier: Apache-2.0
// Dates in the host's time zone. The web view's own zone rules can be older
// than the system's, so when they disagree Scope publishes the system's offsets
// on `window`, and then sends `workfort:time-zone` (Scope's `lib/time-zone.ts`).
import { createSignal } from 'solid-js';

/** `offsetMinutes` is local time minus UTC (UTC-6 is -360), from `fromUtcMs` on. */
export interface TimeZoneOffset {
  fromUtcMs: number;
  offsetMinutes: number;
}

declare global {
  interface Window {
    /** Today's zone only, for when there is no list of offsets. */
    __WORKFORT_TIME_ZONE__?: string;
    /** Oldest first. The first entry also covers all earlier times. */
    __WORKFORT_TIME_ZONE_OFFSETS__?: TimeZoneOffset[];
  }
}

// The globals hold the values; this only makes what was formatted with them update.
const [changes, setChanges] = createSignal(0);
if (typeof window !== 'undefined') window.addEventListener('workfort:time-zone', () => setChanges((n) => n + 1));

const MAX_OFFSET_MINUTES = 18 * 60;

/** The host's offsets, or undefined when there are none or any entry is invalid. */
function hostOffsets(): TimeZoneOffset[] | undefined {
  const list: unknown = typeof window === 'undefined' ? undefined : window.__WORKFORT_TIME_ZONE_OFFSETS__;
  if (!Array.isArray(list) || list.length === 0) return undefined;
  const valid = list.every(
    (o: Partial<TimeZoneOffset> | null, i) =>
      Number.isFinite(o?.fromUtcMs) &&
      Number.isFinite(o?.offsetMinutes) &&
      Math.abs(o!.offsetMinutes!) <= MAX_OFFSET_MINUTES &&
      (i === 0 || o!.fromUtcMs! >= list[i - 1].fromUtcMs)
  );
  return valid ? list : undefined;
}

/** The host's single zone, or undefined when there is none or this engine doesn't know it. */
function hostZone(): string | undefined {
  const zone: unknown = typeof window === 'undefined' ? undefined : window.__WORKFORT_TIME_ZONE__;
  if (typeof zone !== 'string' || !zone) return undefined;
  try {
    new Intl.DateTimeFormat('en', { timeZone: zone });
    return zone;
  } catch {
    return undefined;
  }
}

function offsetAt(offsets: TimeZoneOffset[], ms: number): number {
  return (offsets.filter((o) => o.fromUtcMs <= ms).at(-1) ?? offsets[0]!).offsetMinutes;
}

/** An offset as `Intl` names it in English: `GMT-6`, `GMT+5:30`. */
function offsetName(offsetMinutes: number): string {
  const total = Math.round(Math.abs(offsetMinutes));
  if (total === 0) return 'GMT';
  const minutes = total % 60;
  return `GMT${offsetMinutes < 0 ? '-' : '+'}${Math.floor(total / 60)}${minutes ? `:${String(minutes).padStart(2, '0')}` : ''}`;
}

/**
 * Runs `use` with a formatter and a date for `options.timeZone`, or else the
 * host's zone, or else the browser's. `offset` is set when the date was moved
 * by the host's offset and is shown as UTC, which also works in engines that
 * don't take an offset as a zone.
 */
function inZone<T>(
  date: Date,
  locale: string | undefined,
  options: Intl.DateTimeFormatOptions,
  use: (formatter: Intl.DateTimeFormat, date: Date, offset?: number) => T
): T {
  changes();
  if (options.timeZone) return use(new Intl.DateTimeFormat(locale, options), date);
  const offsets = hostOffsets();
  if (!offsets) return use(new Intl.DateTimeFormat(locale, { ...options, timeZone: hostZone() }), date);
  const offset = offsetAt(offsets, date.getTime());
  return use(new Intl.DateTimeFormat(locale, { ...options, timeZone: 'UTC' }), new Date(date.getTime() + offset * 60_000), offset);
}

/** The parts of a date (without a zone name) in `options.timeZone`, or else in the host's zone, or else in the browser's. */
export function zonedParts(date: Date, locale: string | undefined, options: Omit<Intl.DateTimeFormatOptions, 'timeZoneName'>): Intl.DateTimeFormatPart[] {
  return inZone(date, locale, options, (formatter, d) => formatter.formatToParts(d));
}

/** Formats a date in `options.timeZone`, or else in the host's zone, or else in the browser's. */
export function formatZoned(date: Date, locale: string | undefined, options: Intl.DateTimeFormatOptions): string {
  return inZone(date, locale, options, (formatter, d, offset) => {
    if (offset === undefined || !options.timeZoneName) return formatter.format(d);
    // The formatter would name UTC.
    return formatter.formatToParts(d).map((p) => (p.type === 'timeZoneName' ? offsetName(offset) : p.value)).join('');
  });
}

/** `date.toLocaleString()` in the host's zone. */
export function zonedLocaleString(date: Date): string {
  if (Number.isNaN(date.getTime())) return date.toLocaleString();
  return formatZoned(date, undefined, { year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric' });
}

/** The moment the host's clock shows this time of this day. `month` is 1 to 12. */
export function fromHostTime(year: number, month: number, day: number, hour: number, minute: number): Date {
  changes();
  const wall = Date.UTC(year, month - 1, day, hour, minute);
  const offsets = hostOffsets();
  const timeZone = hostZone();
  if (!offsets && !timeZone) return new Date(year, month - 1, day, hour, minute);
  const offsetMs = (ms: number): number => (offsets ? offsetAt(offsets, ms) * 60_000 : zoneOffsetMs(ms, timeZone!));
  // The offset depends on the moment looked for: the second pass corrects a first guess across a change.
  return new Date(wall - offsetMs(wall - offsetMs(wall)));
}

/** A named zone's offset at a whole minute. */
function zoneOffsetMs(ms: number, timeZone: string): number {
  const parts = new Intl.DateTimeFormat('en', {
    timeZone, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric',
  }).formatToParts(ms);
  const of = (type: string) => Number(parts.find((p) => p.type === type)?.value);
  return Date.UTC(of('year'), of('month') - 1, of('day'), of('hour'), of('minute')) - ms;
}
