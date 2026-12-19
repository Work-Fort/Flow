// SPDX-License-Identifier: Apache-2.0
// `fields.action_urls` of a human-action item: links the assignee needs.
// By convention `[{ "label": "...", "url": "https://..." }]`; bare URL
// strings are accepted too. Only http(s) URLs are ever rendered as links.

export interface ActionLink {
  label: string;
  url: string;
}

/** The URL normalised when it is an absolute http:// or https:// URL, else null. */
export function safeHttpUrl(raw: unknown): string | null {
  if (typeof raw !== 'string') return null;
  const t = raw.trim();
  if (!/^https?:\/\//i.test(t)) return null;
  try {
    const u = new URL(t);
    return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : null;
  } catch {
    return null;
  }
}

/** The safe links of `fields.action_urls`, in order; anything else is dropped. */
export function actionLinks(fields: Record<string, unknown> | null | undefined): ActionLink[] {
  const raw = fields?.action_urls;
  if (!Array.isArray(raw)) return [];
  const out: ActionLink[] = [];
  for (const entry of raw) {
    const obj = typeof entry === 'string' ? { url: entry } : (entry as { label?: unknown; url?: unknown } | null);
    const url = safeHttpUrl(obj?.url);
    if (!url) continue;
    const label = typeof obj?.label === 'string' && obj.label.trim() ? obj.label.trim() : url;
    out.push({ label, url });
  }
  return out;
}
