// SPDX-License-Identifier: Apache-2.0
// Inline field edits submitted with a gate approval (POST /v1/items/{id}/approve
// `fields_patch`). Pure helpers so the detail view and tests share them.

export interface AdhocRow {
  key: string;
  value: string;
}

export interface ApprovalDraft {
  /** Text of each timed-wake `at_field`, keyed by field name. */
  wake: Record<string, string>;
  /** Ad-hoc field rows. An empty value deletes the field. */
  adhoc: AdhocRow[];
}

const RFC3339 = /^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?([Zz]|[+-]\d{2}:\d{2})$/;
const DATE_ONLY = /^\d{4}-\d{2}-\d{2}$/;

/** The text an input shows for a stored field value. */
export function fieldText(v: unknown): string {
  if (v === undefined || v === null) return '';
  return typeof v === 'string' ? v : JSON.stringify(v);
}

/** Initial draft: wake fields pre-filled from the item, no ad-hoc rows. */
export function initialApprovalDraft(fields: Record<string, unknown> | null | undefined, wakeFields: string[]): ApprovalDraft {
  const wake: Record<string, string> = {};
  for (const f of wakeFields) wake[f] = fieldText(fields?.[f]);
  return { wake, adhoc: [] };
}

/** Error text for a wake time value, or '' when it is valid (or empty). */
export function wakeValueError(value: string, allowsDate: boolean): string {
  const v = value.trim();
  if (!v || RFC3339.test(v) || (allowsDate && DATE_ONLY.test(v))) return '';
  return allowsDate ? 'Use an RFC 3339 time (2026-12-24T09:00:00Z) or a date (2026-12-24)' : 'Use an RFC 3339 time (2026-12-24T09:00:00Z)';
}

/**
 * Builds the approval `fields_patch` for the draft relative to the item's
 * fields: changed wake fields are set, cleared ones become `null`; ad-hoc
 * rows with a key are set (or deleted when their value is empty).
 */
export function buildApprovalPatch(fields: Record<string, unknown> | null | undefined, d: ApprovalDraft): Record<string, unknown> {
  const patch: Record<string, unknown> = {};
  for (const [key, raw] of Object.entries(d.wake)) {
    const v = raw.trim();
    const before = fieldText(fields?.[key]);
    if (v === before) continue;
    if (!v) {
      if (fields && key in fields && fields[key] !== null) patch[key] = null;
    } else {
      patch[key] = v;
    }
  }
  for (const row of d.adhoc) {
    const key = row.key.trim();
    if (!key) continue;
    const v = row.value.trim();
    if (v) patch[key] = v;
    else if (fields && key in fields) patch[key] = null;
  }
  return patch;
}

/** Whether the draft holds anything not yet submitted. */
export function approvalDraftEdited(fields: Record<string, unknown> | null | undefined, d: ApprovalDraft | null): boolean {
  if (!d) return false;
  return d.adhoc.length > 0 || Object.entries(d.wake).some(([k, v]) => v.trim() !== fieldText(fields?.[k]));
}
