// SPDX-License-Identifier: Apache-2.0
import type { BadgeWindow } from '../stores/preferences';

const HOUR = 3600;
const DAY = 24 * HOUR;
const ANY_TIME = 'any';

const PRESETS: readonly { window: BadgeWindow; label: string }[] = [
  { window: null, label: 'Any time' },
  { window: HOUR, label: '1 hour' },
  { window: DAY, label: '24 hours' },
  { window: 3 * DAY, label: '3 days' },
  { window: 7 * DAY, label: '1 week' },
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

/** The presets, plus the stored window when it is not one of them. */
export function windowOptions(stored: BadgeWindow): { value: string; label: string }[] {
  const options = PRESETS.map((p) => ({ value: toOptionValue(p.window), label: p.label }));
  if (stored !== null && !PRESETS.some((p) => p.window === stored)) {
    options.push({ value: toOptionValue(stored), label: windowLabel(stored) });
  }
  return options;
}
