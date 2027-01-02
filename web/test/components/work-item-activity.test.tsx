// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setAPIBase } from '../../src/client';
import { QuickView } from '../../src/components/quick-view';
import { createMediaController, MediaGallery } from '../../src/components/media-gallery';
import { WorkItemActivity } from '../../src/components/work-item-activity';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const directory = {
  available: true,
  principals: [
    { kind: 'user', principal: 'sub-kaz', username: 'kaz', display_name: 'Kaz Walker', enabled: true },
    { kind: 'agent', principal: 'agt_dev', username: 'flow-dev', display_name: 'Flow Dev', enabled: true },
  ],
};

const FUTURE = '2099-01-01T00:00:00Z';

function att(id: string, filename: string, content_type: string, over: Record<string, unknown> = {}) {
  return {
    id,
    work_item_id: 'wi_1',
    filename,
    content_type,
    size_bytes: 2048,
    source: 'upload',
    created_at: '2026-12-19T09:00:00Z',
    url: `/media/${id}?exp=1&sig=a`,
    download_url: `/media/${id}?exp=1&sig=a&disposition=attachment`,
    url_expires_at: FUTURE,
    ...over,
  };
}

function cmt(id: string, at: string, over: Record<string, unknown> = {}) {
  return {
    id,
    work_item_id: 'wi_1',
    author_principal: 'sub-kaz',
    body: `body ${id}`,
    attachment_ids: [],
    kind: 'comment',
    created_at: at,
    deleted: false,
    ...over,
  };
}

interface State {
  attachments: ReturnType<typeof att>[];
  comments: ReturnType<typeof cmt>[];
}

let state: State;
let calls: Call[];

function routes(over: Partial<State> = {}) {
  state = {
    attachments: [
      att('att_img', 'shot.png', 'image/png'),
      att('att_vid', 'walkthrough.mp4', 'video/mp4', { source: 'nexus' }),
      att('att_log', 'build.log', 'text/plain', { source: 'sharkfin' }),
    ],
    comments: [
      cmt('cmt_1', '2026-12-19T10:00:00Z', { body: 'Glitch at 01:23 please check' }),
      cmt('cmt_2', '2026-12-19T12:00:00Z', { body: '', deleted: true, deleted_at: '2026-12-19T12:30:00Z' }),
      cmt('cmt_3', '2026-12-19T13:00:00Z', { kind: 'review', author_principal: 'agt_dev', edited_at: '2026-12-19T13:05:00Z', body: 'LGTM' }),
    ],
    ...over,
  };
  calls = mockFetch((c) => {
    const path = c.url.split('?')[0].replace(/^\/forts\/home\/api\/flow/, '');
    if (path === '/v1/items/wi_1/attachments' && c.method === 'GET') {
      // A ListWorkItemAttachmentsResponse: ProtoJSON writes int64 as a string.
      return { body: { attachments: state.attachments.map((a) => ({ ...a, size_bytes: String(a.size_bytes) })) } };
    }
    if (path === '/v1/items/wi_1/attachments' && c.method === 'POST') {
      const file = (c.body as FormData).get('file') as File;
      const a = att('att_new', file.name, file.type);
      return { status: 201, body: a };
    }
    if (path === '/v1/items/wi_1/attachments/urls') {
      const b = c.body as { ids: string[]; disposition: string };
      const urls: Record<string, { url: string; url_expires_at: string }> = {};
      for (const id of b.ids) urls[id] = { url: `/media/${id}?exp=2&sig=b${b.disposition === 'attachment' ? '&disposition=attachment' : ''}`, url_expires_at: FUTURE };
      return { body: { urls } };
    }
    const del = path.match(/^\/v1\/items\/wi_1\/attachments\/(att_\w+)$/);
    if (del && c.method === 'DELETE') return { status: 204 };
    if (path === '/v1/items/wi_1/comments' && c.method === 'GET') return { body: state.comments };
    if (path === '/v1/items/wi_1/comments' && c.method === 'POST') {
      const b = c.body as { body?: string; attachment_ids?: string[]; kind?: string };
      return {
        status: 201,
        body: {
          ...cmt('cmt_new', '2026-12-19T14:00:00Z', { body: b.body ?? '', attachment_ids: b.attachment_ids ?? [], kind: b.kind ?? 'comment' }),
          sharkfin_notice: { channel: 'flow', message_id: 9 },
        },
      };
    }
    const one = path.match(/^\/v1\/items\/wi_1\/comments\/(cmt_\w+)$/);
    if (one && c.method === 'PATCH') {
      const prev = state.comments.find((x) => x.id === one[1])!;
      return { body: { ...prev, body: (c.body as { body: string }).body, edited_at: '2026-12-19T15:00:00Z' } };
    }
    if (one && c.method === 'DELETE') {
      const prev = state.comments.find((x) => x.id === one[1])!;
      return { body: { ...prev, body: '', deleted: true, deleted_at: '2026-12-19T15:00:00Z' } };
    }
    if (path === '/v1/items/wi_1/approvals') {
      return { body: [{ id: 'apr_1', work_item_id: 'wi_1', step_id: 'stp_review', agent_id: 'sub-kaz', decision: 'approved', comment: 'ship it', timestamp: '2026-12-19T11:00:00Z' }] };
    }
    if (path === '/v1/items/wi_1/history') {
      return {
        body: [
          { id: 'h1', work_item_id: 'wi_1', from_step_id: 'stp_dev', to_step_id: 'stp_review', transition_id: 'trn_submit', triggered_by: 'agt_dev', timestamp: '2026-12-19T09:30:00Z' },
        ],
      };
    }
    return undefined;
  });
}

let el: HTMLElement;
let dispose: (() => void) | undefined;

function mountActivity() {
  el = document.createElement('div');
  document.body.append(el);
  dispose = render(
    () => <WorkItemActivity itemId="wi_1" instanceId={undefined} version="v1" directory={directory} stepName={(id) => ({ stp_dev: 'Dev', stp_review: 'Review' })[id] ?? id} stepColor={(id) => (id === 'stp_review' ? 'warning' : 'info')} />,
    el
  );
}

const q = <T extends Element = HTMLElement>(sel: string) => el.querySelector(sel) as T | null;
const qa = (sel: string) => Array.from(el.querySelectorAll(sel)) as HTMLElement[];

beforeEach(() => {
  setAPIBase('/forts/home/api/flow');
});

afterEach(() => {
  dispose?.();
  dispose = undefined;
  el?.remove();
  setAPIBase('');
  vi.unstubAllGlobals();
});

describe('media gallery', () => {
  it('renders players, images and file chips with signed URLs resolved against the API base', async () => {
    routes();
    mountActivity();
    await tick();
    flush();

    const image = q('[data-attachment="att_img"] void-image')!;
    expect(image.getAttribute('lightbox-group')).toBe('wi-wi_1');
    expect(image.querySelector('img')!.getAttribute('src')).toBe('/forts/home/api/flow/media/att_img?exp=1&sig=a');

    const player = q('[data-attachment="att_vid"] void-player')!;
    expect(player.getAttribute('lightbox-group')).toBe('wi-wi_1');
    expect(player.getAttribute('fullscreen')).toBe('lightbox');
    expect(player.hasAttribute('media-session')).toBe(true);
    expect(player.getAttribute('label')).toBe('walkthrough.mp4');
    expect(player.getAttribute('download-src')).toBe('/forts/home/api/flow/media/att_vid?exp=1&sig=a&disposition=attachment');
    const video = player.querySelector('video')!;
    expect(video.hasAttribute('controls')).toBe(true);
    expect(video.getAttribute('preload')).toBe('metadata');
    expect(video.getAttribute('src')).toBe('/forts/home/api/flow/media/att_vid?exp=1&sig=a');

    const chip = q('[data-attachment="att_log"] void-file-chip')!;
    expect(chip.getAttribute('name')).toBe('build.log');
    expect(chip.getAttribute('bytes')).toBe('2048');
    expect(chip.getAttribute('href')).toBe('/forts/home/api/flow/media/att_log?exp=1&sig=a&disposition=attachment');
    expect(q('[data-attachment="att_log"] [data-source="sharkfin"]')!.textContent!.trim()).toBe('Chat');
    expect(q('[data-attachment="att_vid"] [data-source="nexus"]')!.textContent!.trim()).toBe('Compute');
  });

  it.each([false, true])('ends the full-width row below a file with its menu (pictures: %s)', async (pictures) => {
    const noop = () => undefined;
    el = document.createElement('div');
    document.body.append(el);
    dispose = render(
      () => (
        <MediaGallery
          itemId="wi_1"
          attachments={[att('att_img', 'shot.png', 'image/png')]}
          controller={createMediaController(() => [])}
          onExpire={noop}
          onDelete={async () => undefined}
          pictures={pictures}
        />
      ),
      el
    );
    await tick();
    flush();

    const row = q('[data-attachment="att_img"] [data-file-row]')!;
    expect(row.style.getPropertyValue('inline-size')).toBe('100%');
    expect(row.style.justifyContent).toBe('space-between');
    expect(row.style.flexWrap).toBe('nowrap');
    const text = row.firstElementChild as HTMLElement;
    expect(text.localName).toBe('void-row-text');
    expect(text.style.flexGrow).toBe('1');
    expect(text.style.getPropertyValue('min-inline-size')).toMatch(/^0(px)?$/);
    expect(row.lastElementChild!.querySelector('[data-action="more"]')).not.toBeNull();
  });

  it('refreshes signed URLs in place on void-expire, keeping the same media element', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    const player = q('[data-attachment="att_vid"] void-player')!;
    const video = player.querySelector('video')!;
    player.dispatchEvent(new CustomEvent('void-expire', { detail: { reason: 'expires', src: video.src } }));
    q('[data-attachment="att_img"] void-image')!.dispatchEvent(new CustomEvent('void-expire', { detail: { reason: 'error' } }));
    await tick();
    flush();

    const mints = calls.filter((c) => c.url.endsWith('/v1/items/wi_1/attachments/urls'));
    // One coalesced refresh: inline and download URLs.
    expect(mints).toHaveLength(2);
    expect(mints.map((c) => (c.body as { disposition: string }).disposition).sort()).toEqual(['attachment', 'inline']);
    expect((mints[0].body as { ids: string[] }).ids.sort()).toEqual(['att_img', 'att_vid']);

    const after = q('[data-attachment="att_vid"] video')!;
    expect(after).toBe(video);
    expect(after.getAttribute('src')).toBe('/forts/home/api/flow/media/att_vid?exp=2&sig=b');
    expect(q('[data-attachment="att_vid"] void-player')!.getAttribute('download-src')).toBe(
      '/forts/home/api/flow/media/att_vid?exp=2&sig=b&disposition=attachment'
    );
    expect(q('[data-attachment="att_img"] img')!.getAttribute('src')).toBe('/forts/home/api/flow/media/att_img?exp=2&sig=b');
  });

  it('refreshes links that are already expired when the list loads', async () => {
    routes({ attachments: [att('att_vid', 'v.mp4', 'video/mp4', { url_expires_at: '2020-01-01T00:00:00Z' })] });
    mountActivity();
    await tick();
    await tick();
    const mints = calls.filter((c) => c.url.endsWith('/v1/items/wi_1/attachments/urls'));
    expect(mints.length).toBe(2);
    expect((mints[0].body as { ids: string[] }).ids).toEqual(['att_vid']);
  });

  it('deletes an attachment from its menu, after a question', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    const remove = () => q('[data-attachment="att_log"] void-dropdown-menu-item[data-action="delete-attachment"]');
    expect(remove()!.hasAttribute('destructive')).toBe(true);
    expect(q('[data-attachment="att_log"] [data-action="more"]')!.getAttribute('aria-label')).toMatch(/^More actions for .+/);
    click(remove());
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false);
    expect(q('[data-attachment="att_log"] [data-delete-question]')!.textContent).toContain('Delete this file?');
    click(q('[data-attachment="att_log"] [data-action="cancel-delete-attachment"]'));
    expect(q('[data-delete-question]')).toBeNull();
    click(remove());
    click(q('[data-attachment="att_log"] [data-action="confirm-delete-attachment"]'));
    await tick();
    flush();
    expect(calls.find((c) => c.method === 'DELETE')!.url).toBe('/forts/home/api/flow/v1/items/wi_1/attachments/att_log');
    expect(q('[data-attachment="att_log"]')).toBeNull();
  });
});

describe('activity timeline', () => {
  it('interleaves transitions, approvals and comments with kind badges, edited and deleted placeholders', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    const rows = qa('[data-timeline-list] > void-row');
    expect(rows.map((r) => r.dataset.timeline)).toEqual(['transition', 'comment', 'approval', 'comment', 'comment']);
    expect(rows[0].textContent).toContain('Dev');
    expect(rows[0].textContent).toContain('Review');
    expect(rows[0].textContent).toContain('Flow Dev');
    const states = Array.from(rows[0].querySelectorAll('void-state'));
    expect(states.map((x) => [x.textContent, x.getAttribute('color')])).toEqual([['Dev', 'info'], ['Review', 'warning']]);
    expect(states[0].parentElement!.textContent).toBe('Dev → Review');
    expect(rows[0].querySelector('void-tag, void-badge')).toBeNull();
    expect(rows[2].textContent).toContain('approved');
    expect(rows[2].textContent).toContain('ship it');
    expect(rows[1].querySelector('[data-author]')!.textContent).toBe('Kaz Walker');
    expect(rows[3].querySelector('[data-deleted-placeholder]')!.textContent).toBe('[deleted]');
    expect(rows[3].querySelector('[data-action="edit-comment"]')).toBeNull();
    expect(rows[4].querySelector('[data-kind-badge]')!.textContent).toBe('review');
    expect(rows[4].querySelector('[data-edited]')).not.toBeNull();
    expect(rows[1].querySelector('void-avatar')!.getAttribute('initials')).toBe('KW');
  });

  it('renders timestamps as seek buttons that seek the player', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    const btn = q('[data-comment="cmt_1"] [data-timestamp]')!;
    expect(btn.textContent).toBe('01:23');
    const video = q('[data-attachment="att_vid"] video') as HTMLVideoElement;
    click(btn);
    expect(video.currentTime).toBe(83);
  });

  it('shows timestamps as plain text when the item has no playable media', async () => {
    routes({ attachments: [att('att_log', 'build.log', 'text/plain')] });
    mountActivity();
    await tick();
    flush();
    expect(q('[data-comment="cmt_1"] [data-timestamp]')).toBeNull();
    expect(q('[data-comment="cmt_1"] [data-comment-body]')!.textContent).toBe('Glitch at 01:23 please check');
  });

  it('renders comment Markdown as elements, with timestamps inside it', async () => {
    routes();
    state.comments = [cmt('cmt_1', '2026-12-19T10:00:00Z', { body: '**Glitch** at 01:23\n- `x`\n\n<img src=x onerror=alert(1)> ![p](https://track.test/p.png)' })];
    mountActivity();
    await tick();
    flush();
    const body = q('[data-comment="cmt_1"] [data-comment-body]')!;
    expect(body.querySelector('strong')!.textContent).toBe('Glitch');
    expect(body.querySelector('li code')!.textContent).toBe('x');
    expect(body.querySelector('[data-timestamp="83"]')).not.toBeNull();
    expect(body.querySelector('img')).toBeNull();
  });

  it('edits and soft-deletes a comment', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    click(q('[data-comment="cmt_1"] [data-action="edit-comment"]'));
    input(q('[data-comment="cmt_1"] void-textarea[name="edit-comment"]'), 'Fixed text');
    click(q('[data-comment="cmt_1"] [data-action="save-comment"]'));
    await tick();
    flush();
    const patch = calls.find((c) => c.method === 'PATCH')!;
    expect(patch.url).toBe('/forts/home/api/flow/v1/items/wi_1/comments/cmt_1');
    expect(patch.body).toEqual({ body: 'Fixed text' });
    expect(q('[data-comment="cmt_1"] [data-comment-body]')!.textContent).toBe('Fixed text');
    expect(q('[data-comment="cmt_1"] [data-edited]')).not.toBeNull();

    click(q('[data-comment="cmt_1"] [data-action="delete-comment"]'));
    click(q('[data-comment="cmt_1"] [data-action="confirm-delete-comment"]'));
    await tick();
    flush();
    expect(calls.find((c) => c.method === 'DELETE')!.url).toBe('/forts/home/api/flow/v1/items/wi_1/comments/cmt_1');
    // Keeps its chronological slot.
    const rows = qa('[data-timeline-list] > void-row');
    expect(rows[1].dataset.comment).toBe('cmt_1');
    expect(rows[1].querySelector('[data-deleted-placeholder]')).not.toBeNull();
  });
});

describe('composer', () => {
  it('captures the playback time into the draft', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    const video = q('[data-attachment="att_vid"] video') as HTMLVideoElement;
    video.currentTime = 3912;
    input(q('void-compose-input'), 'Look');
    click(q('[data-attachment="att_vid"] [data-action="capture-timestamp"]'));
    expect(q('void-compose-input')!.getAttribute('value')).toBe('Look 1:05:12 ');
  });

  it('uploads dropped files, then posts a review with them and notify_sharkfin', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    const file = new File(['hello'], 'notes.txt', { type: 'text/plain' });
    q('void-dropzone')!.dispatchEvent(new CustomEvent('void-files', { detail: { files: [file], source: 'drop' } }));
    flush();
    expect(q('void-attachment-tray void-file-chip')!.getAttribute('data-upload')).toBe('uploading');
    await tick();
    flush();
    const up = calls.find((c) => c.method === 'POST' && c.url.endsWith('/attachments'))!;
    expect(up.url).toBe('/forts/home/api/flow/v1/items/wi_1/attachments');
    expect((up.body as FormData).get('file')).toBeInstanceOf(File);
    expect(q('void-attachment-tray void-file-chip')!.getAttribute('data-upload')).toBe('done');
    // Shown in the gallery straight away.
    expect(q('[data-attachment="att_new"]')).not.toBeNull();

    input(q('void-compose-input'), 'See the notes @flow');
    const opt = q('void-compose-input-suggestions void-option[data-mention="flow-dev"]');
    expect(opt).not.toBeNull();
    q('void-compose-input')!.dispatchEvent(new CustomEvent('void-select', { detail: { value: 'flow-dev' } }));
    flush();
    expect(q('void-compose-input')!.getAttribute('value')).toBe('See the notes @flow-dev ');

    const seg = q('void-segmented-control[data-action="comment-kind"]')!;
    seg.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'review' } }));
    flush();
    click(q('[data-action="post-comment"]'));
    await tick();
    flush();
    const post = calls.find((c) => c.method === 'POST' && c.url.endsWith('/comments'))!;
    expect(post.body).toEqual({ body: 'See the notes @flow-dev', attachment_ids: ['att_new'], kind: 'review', notify_sharkfin: true });
    expect(q('[data-comment="cmt_new"]')).not.toBeNull();
    expect(q('[data-comment="cmt_new"] [data-kind-badge]')!.textContent).toBe('review');
    expect(q('[data-sharkfin-notice]')!.textContent).toBe('Posted to #flow');
    expect(q('void-attachment-tray void-file-chip')).toBeNull();
    expect(q('void-compose-input')!.getAttribute('value')).toBe('');
  });

  it('can post without a Chat notice and dedupes click + void-submit', async () => {
    routes();
    mountActivity();
    await tick();
    flush();
    const sw = q('void-switch[data-action="notify-sharkfin"]')!;
    sw.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'on', checked: false } }));
    input(q('void-compose-input'), 'quiet note');
    click(q('[data-action="post-comment"]'));
    q('void-compose-input')!.dispatchEvent(new CustomEvent('void-submit', { detail: { value: 'quiet note' }, cancelable: true }));
    await tick();
    const posts = calls.filter((c) => c.method === 'POST' && c.url.endsWith('/comments'));
    expect(posts).toHaveLength(1);
    expect((posts[0].body as { notify_sharkfin: boolean }).notify_sharkfin).toBe(false);
  });
});

describe('media controller', () => {
  it('seeks the last played player, else the first in order', () => {
    const a = document.createElement('video');
    const b = document.createElement('video');
    const ctl = createMediaController(() => ['a', 'b']);
    expect(ctl.seek(5)).toBe(false);
    ctl.register('b', b);
    ctl.register('a', a);
    expect(ctl.current()!.id).toBe('a');
    b.dispatchEvent(new Event('play'));
    expect(ctl.seek(10)).toBe(true);
    expect(b.currentTime).toBe(10);
    ctl.unregister('b');
    expect(ctl.current()!.id).toBe('a');
  });
});

describe('drawer integration', () => {
  it('shows Open in Chat and dispatches workfort:open-route', async () => {
    routes();
    const base = mockFetch((c) => {
      const [path] = c.url.split('?');
      if (path === '/v1/items/wi_1') {
        return {
          body: {
            id: 'wi_1',
            instance_id: 'ins_1',
            title: 'Review cut',
            description: '',
            current_step_id: 'stp_dev',
            priority: 'normal',
            fields: {},
            sharkfin: { channel: 'flow', seq: 42, url: '/chat?channel=flow&seq=42', source: 'gate_card' },
            created_at: '2026-12-19T00:00:00Z',
            updated_at: '2026-12-19T00:00:00Z',
          },
        };
      }
      if (path === '/v1/instances/ins_1') return { body: { id: 'ins_1', template_id: 'tpl_1', name: 'flow-sdlc' } };
      if (path === '/v1/templates/tpl_1') return { body: { id: 'tpl_1', steps: [{ id: 'stp_dev', key: 'dev', name: 'Dev', type: 'task' }], transitions: [] } };
      if (path.endsWith('/attachments') || path.endsWith('/comments') || path.endsWith('/approvals') || path.endsWith('/history')) return { body: [] };
      return undefined;
    });
    void base;
    setAPIBase('');
    el = document.createElement('div');
    document.body.append(el);
    dispose = render(
      () => (
        <QuickView itemId="wi_1" directory={directory} detailHref={(id) => `/flow/work-items/${id}`} onOpenDetail={() => {}} onClose={() => {}} onChanged={() => {}} />
      ),
      el
    );
    await tick();
    flush();
    const btn = q('void-dialog [data-action="open-sharkfin"]')!;
    expect(btn).not.toBeNull();
    expect(btn.getAttribute('title')).toBe('Open #flow#42 in Chat');
    const seen = vi.fn();
    window.addEventListener('workfort:open-route', seen);
    click(btn);
    window.removeEventListener('workfort:open-route', seen);
    expect((seen.mock.calls[0][0] as CustomEvent).detail).toEqual({ path: '/chat?channel=flow&seq=42' });
    expect(q('void-dialog [data-block="facts"]')).not.toBeNull();
    expect(q('void-dialog [data-drawer-section="discussion"] void-compose-input')).not.toBeNull();
  });
});
