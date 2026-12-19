// SPDX-License-Identifier: Apache-2.0
// Activity timeline of a work item: comments, approvals and transitions in
// one chronological list (oldest first).
import type { Approval, Comment, SharkfinLink } from '../stores/media';
import type { WorkItemHistoryEntry } from '../stores/work-items';

export type TimelineEntry =
  | { kind: 'comment'; id: string; at: string; comment: Comment }
  | { kind: 'approval'; id: string; at: string; approval: Approval }
  | { kind: 'transition'; id: string; at: string; transition: WorkItemHistoryEntry };

const time = (iso: string) => {
  const t = Date.parse(iso);
  return Number.isNaN(t) ? 0 : t;
};

/**
 * Interleaves comments, approvals and transitions by time. Ties keep the
 * order transition, approval, comment (a gate decision moves the item, then
 * the discussion follows), and within a kind the server's order. Deleted
 * comments keep their slot.
 */
export function buildTimeline(
  comments: readonly Comment[] | undefined,
  approvals: readonly Approval[] | undefined,
  history: readonly WorkItemHistoryEntry[] | undefined
): TimelineEntry[] {
  const rank = { transition: 0, approval: 1, comment: 2 } as const;
  const entries: (TimelineEntry & { seq: number })[] = [];
  let seq = 0;
  for (const t of history ?? []) entries.push({ kind: 'transition', id: t.id, at: t.timestamp, transition: t, seq: seq++ });
  for (const a of approvals ?? []) entries.push({ kind: 'approval', id: a.id, at: a.timestamp, approval: a, seq: seq++ });
  for (const c of comments ?? []) entries.push({ kind: 'comment', id: c.id, at: c.created_at, comment: c, seq: seq++ });
  entries.sort((a, b) => time(a.at) - time(b.at) || rank[a.kind] - rank[b.kind] || a.seq - b.seq);
  return entries.map(({ seq: _seq, ...e }) => e as TimelineEntry);
}

/** Text of the Sharkfin link: `#channel#seq`, or `#channel` without a seq. */
export function sharkfinLabel(link: Pick<SharkfinLink, 'channel' | 'seq'>): string {
  const ch = link.channel.replace(/^#/, '');
  return link.seq ? `#${ch}#${link.seq}` : `#${ch}`;
}

/** Asks the Scope shell to open the Sharkfin message the item links to. */
export function openSharkfin(link: Pick<SharkfinLink, 'url'>): void {
  window.dispatchEvent(
    new CustomEvent('workfort:open-route', { detail: { path: link.url }, bubbles: true, composed: true })
  );
}
