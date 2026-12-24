// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it, vi } from 'vitest';
import {
  formatBytes,
  formatTimestamp,
  initials,
  insertToken,
  mediaKind,
  mentionQuery,
  parseTimestamp,
  resolveFlowUrl,
  splitTimestamps,
  urlExpiringSoon,
} from '../src/lib/media';
import { buildTimeline, openSharkfin, sharkfinLabel } from '../src/lib/timeline';
import { decodeAttachments, type Approval, type Comment } from '../src/stores/media';
import type { WorkItemHistoryEntry } from '../src/stores/work-items';

describe('decodeAttachments', () => {
  const meta = { id: 'att_1', work_item_id: 'wi_1', filename: 'a.mp4', source: 'upload', created_at: '2026-12-24T00:00:00Z' };
  it('reads the Proto answer, whose sizes are strings', () => {
    const body = { attachments: [{ ...meta, content_type: 'video/mp4', size_bytes: '5368709120' }, meta] };
    expect(decodeAttachments(body)).toEqual([
      { ...meta, content_type: 'video/mp4', size_bytes: 5368709120 },
      { ...meta, content_type: '', size_bytes: 0 },
    ]);
    expect(decodeAttachments({})).toEqual([]);
  });
  it('reads the bare array of an older Flow', () => {
    const old = { ...meta, content_type: 'video/mp4', size_bytes: 3 };
    expect(decodeAttachments([old])).toEqual([old]);
  });
});

describe('mediaKind', () => {
  it('maps content types to players, images and files', () => {
    expect(mediaKind('video/mp4')).toBe('video');
    expect(mediaKind('audio/ogg')).toBe('audio');
    expect(mediaKind('image/png')).toBe('image');
    expect(mediaKind('image/svg+xml')).toBe('file');
    expect(mediaKind('application/pdf')).toBe('file');
    expect(mediaKind('')).toBe('file');
    expect(mediaKind(undefined)).toBe('file');
  });
});

describe('resolveFlowUrl', () => {
  it('prefixes relative signed URLs with the API base', () => {
    expect(resolveFlowUrl('', '/media/att_1?exp=1&sig=x')).toBe('/media/att_1?exp=1&sig=x');
    expect(resolveFlowUrl('/forts/home/api/flow', '/media/att_1?exp=1&sig=x')).toBe('/forts/home/api/flow/media/att_1?exp=1&sig=x');
    expect(resolveFlowUrl('/forts/home/api/flow/', '/media/att_1')).toBe('/forts/home/api/flow/media/att_1');
    expect(resolveFlowUrl('/base', 'media/att_1')).toBe('/base/media/att_1');
  });
  it('leaves absolute URLs and empty values alone', () => {
    expect(resolveFlowUrl('/base', 'https://cdn.example/x.mp4')).toBe('https://cdn.example/x.mp4');
    expect(resolveFlowUrl('/base', '//cdn.example/x.mp4')).toBe('//cdn.example/x.mp4');
    expect(resolveFlowUrl('/base', undefined)).toBe('');
  });
});

describe('urlExpiringSoon', () => {
  const now = Date.parse('2026-12-19T12:00:00Z');
  it('flags links expiring within the margin or already expired', () => {
    expect(urlExpiringSoon('2026-12-19T12:00:30Z', now)).toBe(true);
    expect(urlExpiringSoon('2026-12-19T11:00:00Z', now)).toBe(true);
    expect(urlExpiringSoon('2026-12-19T13:00:00Z', now)).toBe(false);
    expect(urlExpiringSoon(undefined, now)).toBe(false);
    expect(urlExpiringSoon('nonsense', now)).toBe(false);
  });
});

describe('formatBytes', () => {
  it('formats sizes', () => {
    expect(formatBytes(0)).toBe('0 B');
    expect(formatBytes(512)).toBe('512 B');
    expect(formatBytes(1500)).toBe('1.5 kB');
    expect(formatBytes(12_000_000)).toBe('12 MB');
    expect(formatBytes(-1)).toBe('');
  });
});

describe('timestamps', () => {
  it('formats MM:SS and H:MM:SS', () => {
    expect(formatTimestamp(0)).toBe('00:00');
    expect(formatTimestamp(83.9)).toBe('01:23');
    expect(formatTimestamp(3599)).toBe('59:59');
    expect(formatTimestamp(3912)).toBe('1:05:12');
    expect(formatTimestamp(Number.NaN)).toBe('00:00');
  });
  it('parses tokens', () => {
    expect(parseTimestamp('01:23')).toBe(83);
    expect(parseTimestamp('1:05:12')).toBe(3912);
    expect(parseTimestamp('1:23')).toBe(83);
    expect(parseTimestamp('01:75')).toBeNull();
    expect(parseTimestamp('abc')).toBeNull();
  });
  it('splits text into plain runs and timestamp tokens', () => {
    expect(splitTimestamps('See 01:23 and 1:05:12.')).toEqual([
      { text: 'See ' },
      { text: '01:23', seconds: 83 },
      { text: ' and ' },
      { text: '1:05:12', seconds: 3912 },
      { text: '.' },
    ]);
  });
  it('ignores clocks, ratios inside words and decimals', () => {
    expect(splitTimestamps('build 12:30:45:10 v1:20 at 3:15.5')).toEqual([{ text: 'build 12:30:45:10 v1:20 at 3:15.5' }]);
    expect(splitTimestamps('')).toEqual([]);
  });
  it('inserts a token with spacing at the caret or the end', () => {
    expect(insertToken('', '01:23')).toEqual({ text: '01:23 ', caret: 6 });
    expect(insertToken('look', '01:23')).toEqual({ text: 'look 01:23 ', caret: 11 });
    expect(insertToken('at here', '01:23', 2)).toEqual({ text: 'at 01:23 here', caret: 8 });
    expect(insertToken('ab', '01:23', 99)).toEqual({ text: 'ab 01:23 ', caret: 9 });
  });
});

describe('mentionQuery and initials', () => {
  it('finds the @handle being typed', () => {
    expect(mentionQuery('hi @ka', 6)).toEqual({ query: 'ka', start: 3 });
    expect(mentionQuery('@', 1)).toEqual({ query: '', start: 0 });
    expect(mentionQuery('mail a@b', 8)).toBeNull();
    expect(mentionQuery('hi @kaz done', 12)).toBeNull();
  });
  it('builds avatar initials', () => {
    expect(initials('Kaz Walker')).toBe('KW');
    expect(initials('@flow-dev')).toBe('FD');
    expect(initials('kaz')).toBe('KA');
    expect(initials('')).toBe('?');
  });
});

describe('buildTimeline', () => {
  const comment = (id: string, at: string, over: Partial<Comment> = {}): Comment => ({
    id,
    work_item_id: 'wi_1',
    author_principal: 'sub-kaz',
    body: id,
    attachment_ids: [],
    kind: 'comment',
    created_at: at,
    deleted: false,
    ...over,
  });
  const tr = (id: string, at: string): WorkItemHistoryEntry => ({
    id,
    work_item_id: 'wi_1',
    from_step_id: 'a',
    to_step_id: 'b',
    transition_id: 't',
    triggered_by: 'x',
    timestamp: at,
  });
  const ap = (id: string, at: string): Approval => ({ id, work_item_id: 'wi_1', step_id: 's', agent_id: 'x', decision: 'approved', timestamp: at });

  it('interleaves comments, approvals and transitions by time and keeps deleted comments in place', () => {
    const out = buildTimeline(
      [comment('c1', '2026-12-19T10:00:00Z'), comment('c2', '2026-12-19T12:00:00Z', { deleted: true, body: '' })],
      [ap('a1', '2026-12-19T11:00:00Z')],
      [tr('t1', '2026-12-19T09:00:00Z'), tr('t2', '2026-12-19T11:00:00Z')]
    );
    expect(out.map((e) => e.id)).toEqual(['t1', 'c1', 't2', 'a1', 'c2']);
    expect(out[4]).toMatchObject({ kind: 'comment', comment: { deleted: true } });
  });

  it('handles missing lists', () => {
    expect(buildTimeline(undefined, undefined, undefined)).toEqual([]);
  });
});

describe('sharkfin link', () => {
  it('labels channel and seq', () => {
    expect(sharkfinLabel({ channel: 'flow', seq: 42 })).toBe('#flow#42');
    expect(sharkfinLabel({ channel: '#flow' })).toBe('#flow');
  });
  it('dispatches workfort:open-route with the path', () => {
    const seen = vi.fn();
    window.addEventListener('workfort:open-route', seen);
    openSharkfin({ url: '/chat?channel=flow&seq=42' });
    window.removeEventListener('workfort:open-route', seen);
    const ev = seen.mock.calls[0][0] as CustomEvent;
    expect(ev.detail).toEqual({ path: '/chat?channel=flow&seq=42' });
    expect(ev.bubbles).toBe(true);
    expect(ev.composed).toBe(true);
  });
});
