// SPDX-License-Identifier: Apache-2.0
// The day groups of the Action Queue, in the viewer's own time zone.
import { dayNumber, formatDateTime, formatShortDate, formatShortDateTime, formatTime, type FormatOptions } from './datetime';
import { formatZoned, fromHostTime } from './host-time-zone';

export interface DueOptions extends FormatOptions {
  now?: Date;
}

interface Due {
  /** `YYYY-MM-DD` without a time: that day wherever the viewer is. */
  dateOnly: boolean;
  /** Days from today: 0 is today, -1 yesterday. */
  days: number;
  overdue: boolean;
}

// What Flow reads as a due time (domain.ItemDueAt); anything else is no due date.
const DATE = /^\d{4}-\d{2}-\d{2}$/;
const DATE_TIME = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;

const END_OF_DAY = 'End of day';

/** A day without a time is the same day everywhere, so it is shown in UTC. */
const zoneOf = (due: Due, opts: DueOptions): DueOptions => (due.dateOnly ? { ...opts, timeZone: 'UTC' } : opts);

export function readDue(iso: string | undefined, opts: DueOptions = {}): Due | null {
  const s = iso?.trim() ?? '';
  const dateOnly = DATE.test(s);
  const d = new Date(s);
  if ((!dateOnly && !DATE_TIME.test(s)) || Number.isNaN(d.getTime())) return null;
  const now = opts.now ?? new Date();
  const days = dayNumber(d, dateOnly ? 'UTC' : opts.timeZone) - dayNumber(now, opts.timeZone);
  return { dateOnly, days, overdue: dateOnly ? days < 0 : d <= now };
}

/** Whether a due time is the last minute of its day where the viewer is, which stands for the whole day. */
function wholeDay(iso: string, opts: DueOptions): boolean {
  return formatTime(new Date(iso), { ...opts, locale: 'en-GB', hourCycle: 'h23' }) === '23:59';
}

/** What the due cell says under its day heading: the time, or how long ago it was. */
export function dueText(iso: string, opts: DueOptions = {}): string {
  const due = readDue(iso, opts);
  if (!due) return '';
  if (due.days === -1) return 'Yesterday';
  if (due.dateOnly || due.days < -1) return formatShortDate(iso, zoneOf(due, opts));
  return wholeDay(iso, opts) ? END_OF_DAY : formatTime(new Date(iso), opts);
}

/** The due day alone, for a row without a day heading. */
export function dueDay(iso: string, opts: DueOptions = {}): string {
  const due = readDue(iso, opts);
  return due ? formatShortDate(iso, zoneOf(due, opts)) : '';
}

/** The full due time, for a tooltip. */
export function dueTitle(iso: string, opts: DueOptions = {}): string {
  const due = readDue(iso, opts);
  return due ? dayAlone(iso, due, opts) ?? formatDateTime(iso, opts) : formatDateTime(iso, opts);
}

/** The due day and time in short, for a list of facts. */
export function dueShort(iso: string, opts: DueOptions = {}): string {
  const due = readDue(iso, opts);
  return due ? dayAlone(iso, due, opts) ?? formatShortDateTime(iso, opts) : formatShortDateTime(iso, opts);
}

/** The day of a due time that has no time of day to show. */
function dayAlone(iso: string, due: Due, opts: DueOptions): string | undefined {
  const day = formatShortDate(iso, zoneOf(due, opts));
  if (due.dateOnly) return day;
  return wholeDay(iso, opts) ? `${day}, ${END_OF_DAY}` : undefined;
}

export interface DueGroup<T> {
  key: string;
  label: string;
  overdue: boolean;
  entries: T[];
}

function heading(iso: string, due: Due, opts: DueOptions): string {
  if (due.days === 0) return 'Today';
  if (due.days === 1) return 'Tomorrow';
  // A week from now has today's name again.
  if (due.days < 7) return formatZoned(new Date(iso), opts.locale, { weekday: 'long', timeZone: zoneOf(due, opts).timeZone });
  return formatShortDate(iso, zoneOf(due, opts));
}

/** Groups entries by due day: overdue first, then day by day, and no due date last. Entries keep their order. */
export function groupByDue<T extends { dueAt: string }>(entries: readonly T[], opts: DueOptions = {}): DueGroup<T>[] {
  const groups = new Map<number, DueGroup<T>>();
  for (const entry of entries) {
    const due = readDue(entry.dueAt, opts);
    const order = !due ? Infinity : due.overdue ? -1 : due.days;
    let group = groups.get(order);
    if (!group) {
      const label = !due ? 'No due date' : due.overdue ? 'Overdue' : heading(entry.dueAt, due, opts);
      groups.set(order, (group = { key: String(order), label, overdue: !!due?.overdue, entries: [] }));
    }
    group.entries.push(entry);
  }
  return [...groups].sort(([a], [b]) => a - b).map(([, g]) => g);
}

/** The due time of a picked day (`YYYY-MM-DD`): its last minute where the viewer is. */
export function endOfDay(day: string): string {
  const [y, m, d] = day.split('-').map(Number);
  return fromHostTime(y!, m!, d!, 23, 59).toISOString();
}

/** Today where the viewer is, as `YYYY-MM-DD`. */
export function today(now = new Date()): string {
  return new Date(dayNumber(now) * 86_400_000).toISOString().slice(0, 10);
}
