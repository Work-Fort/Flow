// SPDX-License-Identifier: Apache-2.0
// Checklists and progress in a work item's free-form values, for the blocks of
// the quick view. Values are untrusted: what cannot be read is left out.

export interface ChecklistEntry {
  text: string;
  done: boolean;
  /** Short text beside the entry, such as who does it. */
  note?: string;
}

const TASK = /^\s*(?:(?:[-*+]|\d+[.)])\s+)?\[([ xX])\]\s+(.+?)\s*$/;

function task(line: string): ChecklistEntry | undefined {
  const m = TASK.exec(line);
  return m ? { text: m[2], done: m[1] !== ' ' } : undefined;
}

/**
 * The entries of a checklist: the `- [x]` lines of a text, or a list of
 * `{text, done?, note?}` objects and strings (open, unless they start with `[x]`).
 */
export function checklistEntries(value: unknown): ChecklistEntry[] {
  if (typeof value === 'string') return value.split('\n').flatMap((l) => task(l) ?? []);
  if (!Array.isArray(value)) return [];
  return value.flatMap((v: unknown): ChecklistEntry[] => {
    if (typeof v === 'string') return v.trim() ? [task(v) ?? { text: v.trim(), done: false }] : [];
    if (typeof v !== 'object' || v === null) return [];
    const { text, done, note } = v as Record<string, unknown>;
    if (typeof text !== 'string' || !text.trim()) return [];
    return [{ text: text.trim(), done: done === true, note: typeof note === 'string' && note.trim() ? note.trim() : undefined }];
  });
}

export interface Progress {
  value: number;
  max: number;
  /** A share of 100 and not a count. */
  percent: boolean;
}

/**
 * How far something is: a number (out of `max`, or a percentage without it),
 * `{done, total}`, or the done entries of a checklist.
 */
export function progressOf(value: unknown, max?: number): Progress | undefined {
  const of = (done: unknown, total: unknown, percent = false): Progress | undefined =>
    typeof done === 'number' && typeof total === 'number' && Number.isFinite(done) && Number.isFinite(total) && total > 0
      ? { value: Math.min(Math.max(done, 0), total), max: total, percent }
      : undefined;
  if (typeof value === 'number') return of(value, max ?? 100, max === undefined);
  if (typeof value === 'object' && value !== null && !Array.isArray(value)) {
    const { done, total } = value as Record<string, unknown>;
    return of(done, total);
  }
  const entries = checklistEntries(value);
  return of(entries.filter((e) => e.done).length, entries.length);
}
