// SPDX-License-Identifier: Apache-2.0
import type { BadgeWindow } from '../stores/preferences';

const HOUR = 3600;
const DAY = 24 * HOUR;
const ANY_TIME = 'any';

export interface Horizon {
  window: BadgeWindow;
  label: string;
  /** The label on a phone, if another. */
  short?: string;
  /** Ends "Nothing due in the next"; not for a window that has no such end. */
  range?: string;
}

/** The choices, here and on the Action Queue. */
export const HORIZONS: readonly Horizon[] = [
  { window: DAY, label: '24 hours', short: '24 h', range: '24 hours' },
  { window: 3 * DAY, label: '3 days', range: '3 days' },
  { window: 7 * DAY, label: 'Week', range: 'week' },
  { window: 30 * DAY, label: 'Month', range: 'month' },
  { window: null, label: 'All' },
];

/** A window that is not a preset (other Flow clients can set any), in its largest whole unit. */
export function windowLabel(seconds: number): string {
  if (seconds === 0) return 'Only overdue';
  const units: [number, string][] = [[DAY, 'day'], [HOUR, 'hour'], [60, 'minute'], [1, 'second']];
  const [size, unit] = units.find(([s]) => seconds % s === 0) ?? [1, 'second'];
  const count = seconds / size;
  return `${count} ${unit}${count === 1 ? '' : 's'}`;
}

/** The `<option>` value of a window, and back. */
export const toOptionValue = (window: BadgeWindow): string => (window === null ? ANY_TIME : String(window));
export const fromOptionValue = (value: string): BadgeWindow => (value === ANY_TIME ? null : Number(value));

/** The presets, plus each of `windows` in its place when it is not one of them. */
export function horizons(...windows: (BadgeWindow | undefined)[]): Horizon[] {
  const out = [...HORIZONS];
  for (const window of windows) {
    if (window === undefined || window === null || out.some((h) => h.window === window)) continue;
    const label = windowLabel(window);
    out.push({ window, label, range: window === 0 ? undefined : label });
  }
  const size = (h: Horizon) => h.window ?? Infinity;
  return out.sort((a, b) => size(a) - size(b));
}

export function windowOptions(stored: BadgeWindow): { value: string; label: string }[] {
  return horizons(stored).map((h) => ({ value: toOptionValue(h.window), label: h.label }));
}

/** A window as the queue's `due_within`, which is also what GET /v1/items takes except for "all". */
export const toDueWithin = (window: BadgeWindow): string => (window === null ? 'all' : `${window}s`);

/** The window of a `due_within`, or undefined when there is none or it can't be read. */
export function fromDueWithin(value: string | undefined): BadgeWindow | undefined {
  if (value === 'all') return null;
  const m = /^(\d+(?:\.\d+)?)s$/.exec(value ?? '');
  return m ? Number(m[1]) : undefined;
}
