// SPDX-License-Identifier: Apache-2.0
// Helpers for the free-form `fields` object on work items: type inference
// for ad-hoc keys, display formatting, and text <-> value parsing.
import type { FieldHint, FieldHintType } from './ui-config';

/** Editor kind for a field: a hinted type, or `json` for raw values. */
export type FieldKind = FieldHintType | 'json';

export function inferFieldKind(value: unknown): FieldKind {
  if (typeof value === 'boolean') return 'boolean';
  if (typeof value === 'number') return 'number';
  if (typeof value === 'string') return value.includes('\n') ? 'markdown' : 'string';
  if (Array.isArray(value) && value.every((v) => typeof v === 'string')) return 'string_list';
  return 'json';
}

export function kindForField(key: string, value: unknown, hints: FieldHint[] | undefined): FieldKind {
  const hint = hints?.find((h) => h.key === key);
  return hint ? hint.type : inferFieldKind(value);
}

/** Text of a value; empty for one that is not set. */
export function formatFieldValue(value: unknown): string {
  if (value === null || value === undefined || value === '') return '';
  if (typeof value === 'string') return value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  if (Array.isArray(value) && value.every((v) => typeof v !== 'object' || v === null)) return value.join(', ');
  return JSON.stringify(value);
}

/** Whether a value says nothing: unset, blank text, or an empty list or object. */
export function isEmptyValue(value: unknown): boolean {
  if (value === null || value === undefined) return true;
  if (typeof value === 'string') return value.trim() === '';
  return typeof value === 'object' && Object.values(value).every(isEmptyValue);
}

/** Text to read as Markdown rather than as a name, branch, ID or URL. */
export function isLongText(value: string): boolean {
  return value.trim().includes('\n') || (value.length > 120 && /\s/.test(value.trim()));
}

/** The value a fresh field of the given kind starts with. */
export function emptyValueFor(kind: FieldKind): unknown {
  switch (kind) {
    case 'boolean':
      return false;
    case 'number':
      return 0;
    case 'string_list':
      return [];
    case 'json':
      return null;
    default:
      return '';
  }
}

export type ParseResult = { ok: true; value: unknown } | { ok: false; error: string };

/** Parses raw editor text into a value of the given kind. */
export function parseFieldText(kind: FieldKind, text: string): ParseResult {
  switch (kind) {
    case 'number': {
      if (text.trim() === '') return { ok: false, error: 'Enter a number' };
      const n = Number(text);
      return Number.isFinite(n) ? { ok: true, value: n } : { ok: false, error: 'Not a number' };
    }
    case 'boolean':
      return { ok: true, value: text === 'true' };
    case 'string_list':
      return { ok: true, value: text.split('\n').map((s) => s.trim()).filter(Boolean) };
    case 'json':
      try {
        return { ok: true, value: JSON.parse(text) };
      } catch {
        return { ok: false, error: 'Invalid JSON' };
      }
    default:
      return { ok: true, value: text };
  }
}

/** Renders a value as editor text for the given kind (inverse of parseFieldText). */
export function fieldText(kind: FieldKind, value: unknown): string {
  if (value === undefined) return '';
  switch (kind) {
    case 'string_list':
      return Array.isArray(value) ? value.map(String).join('\n') : value == null ? '' : String(value);
    case 'json':
      return JSON.stringify(value, null, 2);
    default:
      return value == null ? '' : typeof value === 'object' ? JSON.stringify(value) : String(value);
  }
}

/** Shallow structural equality good enough for JSON values. */
export function jsonEqual(a: unknown, b: unknown): boolean {
  return JSON.stringify(a) === JSON.stringify(b);
}

/**
 * Computes a `fields_patch` turning `before` into `after`: changed/added
 * keys carry their new value, removed keys carry `null`.
 */
export function diffFields(before: Record<string, unknown>, after: Record<string, unknown>): Record<string, unknown> {
  const patch: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(after)) {
    if (!(k in before) || !jsonEqual(before[k], v)) patch[k] = v;
  }
  for (const k of Object.keys(before)) {
    if (!(k in after)) patch[k] = null;
  }
  return patch;
}
