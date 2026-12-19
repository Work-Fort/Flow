// SPDX-License-Identifier: Apache-2.0
// Pure helpers of the work-item media gallery, timeline and composer.
import type { Attachment } from '../stores/media';

export type MediaKind = 'video' | 'audio' | 'image' | 'file';

/** How an attachment is shown: a player, an image or a file chip. */
export function mediaKind(contentType: string | undefined | null): MediaKind {
  const t = (contentType ?? '').toLowerCase();
  if (t.startsWith('video/')) return 'video';
  if (t.startsWith('audio/')) return 'audio';
  // SVG can carry script; void-image never draws it as a thumbnail either.
  if (t.startsWith('image/') && !t.startsWith('image/svg')) return 'image';
  return 'file';
}

export const isPlayable = (a: Pick<Attachment, 'content_type'>) => {
  const k = mediaKind(a.content_type);
  return k === 'video' || k === 'audio';
};

/**
 * Resolves a URL Flow returned relative to its own base (`/media/att_1?…`)
 * against the API base the MFE was mounted with, so it works both standalone
 * and behind Scope's `/forts/<fort>/api/flow` proxy. Absolute URLs pass through.
 */
export function resolveFlowUrl(base: string, url: string | undefined | null): string {
  if (!url) return '';
  if (/^[a-z][a-z0-9+.-]*:/i.test(url) || url.startsWith('//')) return url;
  const b = (base ?? '').replace(/\/+$/, '');
  return url.startsWith('/') ? `${b}${url}` : `${b}/${url}`;
}

/** Whether a signed URL expires within `marginMs` of `now` (or already has). */
export function urlExpiringSoon(expiresAt: string | undefined | null, now = Date.now(), marginMs = 60_000): boolean {
  if (!expiresAt) return false;
  const t = Date.parse(expiresAt);
  if (Number.isNaN(t)) return false;
  return t - now <= marginMs;
}

/** Human byte size in SI units, as <void-file-chip> shows them: 512 B, 1.5 kB, 12 MB. */
export function formatBytes(n: number | undefined | null): string {
  if (n === undefined || n === null || !Number.isFinite(n) || n < 0) return '';
  const units = ['B', 'kB', 'MB', 'GB', 'TB'];
  let v = n;
  let i = 0;
  while (v >= 1000 && i < units.length - 1) {
    v /= 1000;
    i++;
  }
  const digits = i === 0 || v >= 10 ? 0 : 1;
  return `${v.toFixed(digits)} ${units[i]}`;
}

/** Media position as MM:SS, or H:MM:SS from one hour on. */
export function formatTimestamp(seconds: number): string {
  const total = Math.max(0, Math.floor(Number.isFinite(seconds) ? seconds : 0));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const pad = (x: number) => String(x).padStart(2, '0');
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${pad(m)}:${pad(s)}`;
}

/** Seconds of a `MM:SS` / `H:MM:SS` token, or null when it is not one. */
export function parseTimestamp(token: string): number | null {
  const m = /^(?:(\d{1,2}):)?([0-5]?\d):([0-5]\d)$/.exec(token.trim());
  if (!m) return null;
  return (m[1] ? Number(m[1]) * 3600 : 0) + Number(m[2]) * 60 + Number(m[3]);
}

export type TextSegment = { text: string } | { text: string; seconds: number };

// A timestamp stands alone: not part of a longer clock (12:30:45:10), a ratio
// in a word, or a decimal.
const TIMESTAMP_RE = /(?<![\w:.])(?:\d{1,2}:)?[0-5]?\d:[0-5]\d(?![\w:]|\.\d)/g;

/** Splits text into plain runs and `MM:SS` / `H:MM:SS` timestamp tokens. */
export function splitTimestamps(text: string): TextSegment[] {
  const out: TextSegment[] = [];
  let last = 0;
  for (const m of text.matchAll(TIMESTAMP_RE)) {
    const seconds = parseTimestamp(m[0]);
    if (seconds === null) continue;
    if (m.index! > last) out.push({ text: text.slice(last, m.index) });
    out.push({ text: m[0], seconds });
    last = m.index! + m[0].length;
  }
  if (last < text.length) out.push({ text: text.slice(last) });
  return out;
}

/**
 * Inserts `token` into `text` at `pos` (the end when out of range), with a
 * space either side where it would touch other text. Returns the new text and
 * the caret position after the token.
 */
export function insertToken(text: string, token: string, pos?: number): { text: string; caret: number } {
  const at = pos === undefined || pos < 0 || pos > text.length ? text.length : pos;
  const before = text.slice(0, at);
  const after = text.slice(at);
  const lead = before && !/\s$/.test(before) ? ' ' : '';
  const trail = after && !/^\s/.test(after) ? ' ' : after ? '' : ' ';
  const next = `${before}${lead}${token}${trail}${after}`;
  return { text: next, caret: before.length + lead.length + token.length + trail.length };
}

/** `@query` being typed right before the caret, for mention suggestions. */
export function mentionQuery(text: string, caret: number): { query: string; start: number } | null {
  const before = text.slice(0, Math.max(0, Math.min(caret, text.length)));
  const m = /(^|\s)@([\w.-]*)$/.exec(before);
  if (!m) return null;
  return { query: m[2], start: before.length - m[2].length - 1 };
}

/** Initials of a display name or handle, for <void-avatar>. */
export function initials(name: string | undefined | null): string {
  const words = (name ?? '').replace(/^@/, '').split(/[\s._-]+/).filter(Boolean);
  if (words.length === 0) return '?';
  return (words.length === 1 ? words[0].slice(0, 2) : words[0][0] + words[words.length - 1][0]).toUpperCase();
}
