// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { setAPIBase } from '../../src/client';
import { WorkItemActivity } from '../../src/components/work-item-activity';
import { forgetViewers } from '../../src/lib/sharkfin-reactions';
import { tick } from '../helpers';

const FLOW = '/forts/home/api/flow';
const CHAT = '/forts/home/api/sharkfin';
const BATCH = '/api/v1/messages/reactions/batch';

interface Group {
  emoji: string;
  users: string[];
  id?: string;
  retired?: boolean;
  redacted?: boolean;
}

const comment = (id: string, over: Record<string, unknown> = {}) => ({
  id,
  work_item_id: 'wi_1',
  author_principal: 'kaz',
  body: id,
  attachment_ids: [],
  kind: 'comment',
  created_at: '2027-01-01T10:00:00Z',
  deleted: false,
  ...over,
});
const notified = (id: string, message_id: number, over = {}) => comment(id, { sharkfin_notice: { channel: 'flow', message_id }, ...over });

/** Sharkfin, as the viewer `me` sees it. */
class Chat {
  me = 'kaz';
  groups: Record<number, Group[]> = {};
  calls: { method: string; path: string; credentials?: RequestCredentials; auth: boolean; cache?: RequestCache; ids?: string[] }[] = [];
  /** Status to answer with instead, by method. */
  refuse: { read?: number; write?: number; custom?: number; batch?: number } = {};
  /** Messages that are gone or that the viewer may not read. */
  hidden = new Set<number>();
  /** Changes that happen, but whose answer is lost. */
  lostReplies = 0;

  paths(method: string) {
    return this.calls.filter((c) => c.method === method && c.path.includes('/reactions')).map((c) => c.path.replace('/api/v1/messages/', ''));
  }

  /** The messages of each batch. */
  batches() {
    return this.calls.filter((c) => c.path === BATCH).map((c) => c.ids!.map(Number));
  }

  wire(id: number) {
    return {
      message_id: String(id),
      reactions: (this.groups[id] ?? []).map((g) => ({
        emoji: g.emoji,
        count: g.users.length,
        users: g.users,
        ...(g.id && !g.redacted ? { custom_emoji_id: g.id } : {}),
        ...(g.id
          ? { custom_emoji: { kind: 'CUSTOM_MEDIA_KIND_EMOJI', ...(g.redacted ? { redacted: true } : { id: g.id, name: 'party', alt_text: 'Party', ...(g.retired ? { retired: true } : { media_url: `/api/v1/custom-media/${g.id}/content` }) }) } }
          : {}),
      })),
    };
  }

  answer(method: string, url: string, ids: string[] = []): Response {
    const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
    const [path, query] = url.split('?');
    if (path === '/api/v1/auth/session') return json({ auth_method: 'session', identity: { username: this.me } });
    if (path === '/api/v1/custom-media') {
      if (this.refuse.custom) return new Response('no', { status: this.refuse.custom });
      expect(new URLSearchParams(query).get('kind')).toBe('CUSTOM_MEDIA_KIND_EMOJI');
      return json({ assets: [{ id: 'cm_1', kind: 'CUSTOM_MEDIA_KIND_EMOJI', scope: 'CUSTOM_MEDIA_SCOPE_FORT', name: 'party', alt_text: 'Party', media_url: '/api/v1/custom-media/cm_1/content' }] });
    }
    if (path === BATCH) {
      expect(method).toBe('POST');
      const status = this.refuse.batch ?? this.refuse.read ?? (ids.length > 100 ? 400 : 200);
      if (status !== 200) return new Response('no', { status });
      // In no promised order.
      return json({ messages: ids.map(Number).filter((id) => !this.hidden.has(id)).reverse().map((id) => this.wire(id)) });
    }
    const m = /^\/api\/v1\/messages\/(\d+)\/reactions(?:\/(custom\/)?(.+))?$/.exec(path!)!;
    const id = Number(m[1]);
    const refused = this.refuse[method === 'GET' ? 'read' : 'write'];
    if (this.hidden.has(id)) return new Response('not found', { status: 404 });
    if (refused) return new Response('forbidden by policy', { status: refused });
    if (method !== 'GET') {
      const key = decodeURIComponent(m[3]!);
      const groups = (this.groups[id] ??= []);
      let g = groups.find((x) => (m[2] ? x.id === key : !x.id && x.emoji === key));
      if (method === 'PUT') {
        if (!g) groups.push((g = { emoji: m[2] ? ':party:' : key, users: [], ...(m[2] ? { id: key } : {}) }));
        if (!g.users.includes(this.me)) g.users.push(this.me);
      } else if (g) {
        g.users = g.users.filter((u) => u !== this.me);
        this.groups[id] = groups.filter((x) => x.users.length > 0);
      }
      if (this.lostReplies > 0) {
        this.lostReplies--;
        return new Response('bad gateway', { status: 502 });
      }
    }
    return json(this.wire(id));
  }
}

let el: HTMLElement;
let dispose: (() => void) | undefined;
let chat: Chat;
let flowCalls: string[];

function mount(comments: unknown[], base = FLOW) {
  setAPIBase(base);
  flowCalls = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET';
      if (url.startsWith(CHAT)) {
        const path = url.slice(CHAT.length);
        const ids = init?.body ? (JSON.parse(String(init.body)) as { message_ids: string[] }).message_ids : undefined;
        chat.calls.push({ method, path, credentials: init?.credentials, auth: new Headers(init?.headers).has('authorization'), cache: init?.cache, ids });
        return chat.answer(method, path, ids);
      }
      flowCalls.push(`${method} ${url}`);
      const body = url.endsWith('/comments') ? comments : url.endsWith('/attachments') ? {} : [];
      return new Response(JSON.stringify(body));
    })
  );
  el = document.createElement('div');
  document.body.append(el);
  dispose = render(
    () => <WorkItemActivity itemId="wi_1" instanceId={undefined} version="v1" directory={{ available: true, principals: [] }} stepName={(id) => id} stepColor={() => 'info'} />,
    el
  );
}

const settle = async () => {
  await tick();
  flush();
};
const bar = (message: number) => el.querySelector(`[data-comment-reactions="${message}"]`);
/** The pills under a comment: "emoji count", with a * on the viewer's own. */
const pills = (message: number) =>
  Array.from(bar(message)?.querySelectorAll('void-reaction') ?? []).map((p) => `${p.getAttribute('value')} ${p.getAttribute('count')}${p.hasAttribute('pressed') ? '*' : ''}`);
const pill = (message: number, value: string) => bar(message)!.querySelector(`void-reaction[value="${value}"]`)!;
const press = async (message: number, value: string) => {
  const e = new CustomEvent('void-change', { bubbles: true, cancelable: true, detail: { value } });
  pill(message, value).dispatchEvent(e);
  expect(e.defaultPrevented).toBe(true);
  await settle();
};
const openPicker = async (message: number) => {
  bar(message)!.querySelector('void-popover')!.dispatchEvent(new CustomEvent('void-open', { bubbles: true }));
  flush();
  await settle();
  return bar(message)!.querySelector('void-emoji-picker') as HTMLElement & { custom: { value: string; src: string }[]; quick: string[] };
};
const pick = async (picker: Element, value: string) => {
  picker.dispatchEvent(new CustomEvent('void-select', { bubbles: true, detail: { value } }));
  await settle();
};

/** An IntersectionObserver whose rows come into view when told. */
function stubObserver() {
  const seen = new Map<Element, (on: boolean) => void>();
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      private el?: Element;
      constructor(private cb: (e: { isIntersecting: boolean }[]) => void) {}
      observe(row: Element) {
        this.el = row;
        seen.set(row, (on) => this.cb([{ isIntersecting: on }]));
      }
      disconnect() {
        if (this.el) seen.delete(this.el);
      }
    }
  );
  return { rows: seen, show: (id: string, on = true) => seen.get(el.querySelector(`[data-comment="${id}"]`)!)!(on) };
}

afterEach(() => {
  dispose?.();
  dispose = undefined;
  el?.remove();
  setAPIBase('');
  forgetViewers();
  vi.unstubAllGlobals();
});

describe('TestCommentReactionJourney', () => {
  it('shows each comment the reactions of its own message, and changes them as the viewer', async () => {
    chat = new Chat();
    chat.groups = { 11: [{ emoji: '👍', users: ['kaz', 'flow-dev'] }], 12: [{ emoji: '🎉', users: ['a', 'b', 'c', 'd', 'e', 'f'] }] };
    mount([notified('cmt_1', 11), notified('cmt_2', 12)]);
    await settle();
    expect(pills(11)).toEqual(['👍 2*']);
    expect(pills(12)).toEqual(['🎉 6']);
    expect(pill(11, '👍').getAttribute('label')).toBe('👍 reacted by kaz and flow-dev');
    expect(bar(12)!.querySelector('void-tooltip-content')!.textContent).toBe('a, b, c, d +2 more');

    await press(12, '🎉');
    expect(pills(12)).toEqual(['🎉 7*']);
    await press(11, '👍');
    expect(pills(11)).toEqual(['👍 1']);
    expect(chat.paths('PUT')).toEqual(['12/reactions/%F0%9F%8E%89']);
    expect(chat.paths('DELETE')).toEqual(['11/reactions/%F0%9F%91%8D']);

    // The viewer's own session, and nothing through Flow.
    expect(chat.calls.every((c) => c.credentials === 'same-origin' && !c.auth)).toBe(true);
    expect(chat.calls.filter((c) => c.path === '/api/v1/auth/session')).toHaveLength(1);
    expect(flowCalls.filter((c) => /reaction/.test(c))).toEqual([]);
  });

  it('adds emojis from the picker, custom ones by their ID', async () => {
    chat = new Chat();
    mount([notified('cmt_1', 11)]);
    await settle();
    expect(pills(11)).toEqual([]);
    expect(bar(11)!.querySelector('void-emoji-picker')).toBeNull();
    expect(chat.calls.some((c) => c.path.startsWith('/api/v1/custom-media'))).toBe(false);

    const picker = await openPicker(11);
    expect(picker.quick).toEqual(['👍', '👀', '🎉', '❤️', '🚀', '✅']);
    expect(picker.custom).toMatchObject([{ value: 'cm_1', src: `${CHAT}/api/v1/custom-media/cm_1/content` }]);
    await pick(picker, '🚀');
    await pick(picker, 'cm_1');
    expect(pills(11)).toEqual(['🚀 1*', 'cm_1 1*']);
    expect(chat.paths('PUT')).toEqual(['11/reactions/%F0%9F%9A%80', '11/reactions/custom/cm_1']);
    expect(pill(11, 'cm_1').querySelector('img')!.getAttribute('src')).toBe(`${CHAT}/api/v1/custom-media/cm_1/content`);
    await press(11, 'cm_1');
    expect(chat.paths('DELETE')).toEqual(['11/reactions/custom/cm_1']);
    expect(pills(11)).toEqual(['🚀 1*']);
  });

  it('offers only standard emojis to those who may not use custom ones', async () => {
    chat = new Chat();
    chat.refuse.custom = 403;
    mount([notified('cmt_1', 11)]);
    await settle();
    const picker = await openPicker(11);
    expect(picker.custom).toEqual([]);
    await pick(picker, '👀');
    expect(pills(11)).toEqual(['👀 1*']);
  });

  it('keeps hidden and retired custom emojis as Chat does', async () => {
    chat = new Chat();
    chat.groups = {
      11: [
        { emoji: ':custom:', id: 'cm_7', users: ['a'], redacted: true },
        { emoji: ':custom:', id: 'cm_8', users: ['b'], redacted: true },
        { emoji: ':party:', id: 'cm_9', users: ['kaz'], retired: true },
        { emoji: ':party:', id: 'cm_10', users: ['a'], retired: true },
      ],
    };
    mount([notified('cmt_1', 11)]);
    await settle();
    const all = Array.from(bar(11)!.querySelectorAll('void-reaction'));
    expect(all.map((p) => p.hasAttribute('disabled'))).toEqual([true, true, false, true]);
    expect(all[2]!.textContent).toBe(':party:');
  });

  it('shows a reaction made in Chat when the viewer comes back', async () => {
    chat = new Chat();
    mount([notified('cmt_1', 11)]);
    await settle();
    chat.groups[11] = [{ emoji: '✅', users: ['flow-dev'] }];
    window.dispatchEvent(new Event('focus'));
    await settle();
    expect(pills(11)).toEqual(['✅ 1']);
  });

  it('recovers from a lost answer without reacting twice', async () => {
    chat = new Chat();
    chat.groups = { 11: [{ emoji: '👍', users: ['flow-dev'] }] };
    chat.lostReplies = 1;
    mount([notified('cmt_1', 11)]);
    await settle();
    await press(11, '👍');
    expect(pills(11)).toEqual(['👍 2*']);
    expect(chat.paths('PUT')).toHaveLength(1);
  });

  it.each([401, 403, 404])('omits the reactions when Chat answers %i, and asks nobody else', async (status) => {
    chat = new Chat();
    chat.refuse.read = status;
    mount([notified('cmt_1', 11)]);
    await settle();
    expect(el.querySelector('[data-comment="cmt_1"]')).not.toBeNull();
    expect(bar(11)).toBeNull();
    expect(el.querySelector('void-banner')).toBeNull();
    expect(chat.paths('GET')).toEqual(['11/reactions']);
    expect(flowCalls.filter((c) => /reaction/.test(c))).toEqual([]);
  });

  it('drops the reactions when access is revoked', async () => {
    chat = new Chat();
    chat.groups = { 11: [{ emoji: '👍', users: ['flow-dev'] }] };
    mount([notified('cmt_1', 11)]);
    await settle();
    chat.refuse = { read: 403, write: 403 };
    await press(11, '👍');
    expect(bar(11)).toBeNull();
  });

  it('offers the add button as a pill with an icon, also without reactions', async () => {
    chat = new Chat();
    chat.groups = { 11: [{ emoji: '👍', users: ['flow-dev'] }] };
    mount([notified('cmt_1', 11), notified('cmt_2', 12)]);
    await settle();
    for (const message of [11, 12]) {
      const add = bar(message)!.querySelector<HTMLElement>('void-popover-trigger > [data-action="add-reaction"]')!;
      expect(add.matches('button[type="button"].flow-react-add')).toBe(true);
      expect(add.getAttribute('aria-label')).toBe('Add reaction');
      expect(add.textContent).toBe('');
      const icon = add.querySelector('svg')!;
      expect(icon.getAttribute('viewBox')).toBe('0 0 24 24');
      expect(icon.getAttribute('aria-hidden')).toBe('true');
    }
  });

  it('only shows the reactions to those who may read, but not react', async () => {
    chat = new Chat();
    chat.groups = { 11: [{ emoji: '👍', users: ['flow-dev'] }] };
    chat.refuse.write = 403;
    mount([notified('cmt_1', 11)]);
    await settle();
    await press(11, '👍');
    expect(pills(11)).toEqual(['👍 1']);
    expect(pill(11, '👍').hasAttribute('disabled')).toBe(true);
    expect(bar(11)!.querySelector('[data-action="add-reaction"]')).toBeNull();
  });

  it('asks nothing for comments without a message, deleted ones, or without Chat next to Flow', async () => {
    chat = new Chat();
    const comments = [comment('cmt_1'), comment('cmt_2', { sharkfin_notice: { channel: 'flow', error: 'unavailable' } }), notified('cmt_3', 13, { deleted: true, body: '' })];
    mount(comments);
    await settle();
    expect(el.querySelectorAll('[data-comment]')).toHaveLength(3);
    expect(el.querySelector('[data-comment-reactions]')).toBeNull();
    expect(chat.calls).toEqual([]);
    dispose!();
    el.remove();

    mount([notified('cmt_1', 11)], '');
    await settle();
    expect(el.querySelector('[data-comment="cmt_1"]')).not.toBeNull();
    expect(el.querySelector('[data-comment-reactions]')).toBeNull();
    expect(chat.calls).toEqual([]);
  });

  it('without batches, reads only the comments in view, once each, and refreshes only those', async () => {
    chat = new Chat();
    chat.refuse.batch = 404;
    const view = stubObserver();
    mount(Array.from({ length: 200 }, (_, i) => notified(`cmt_${i}`, 100 + i)));
    await settle();
    expect(view.rows.size).toBe(200);
    expect(chat.calls).toEqual([]);
    view.show('cmt_3');
    view.show('cmt_4');
    await settle();
    expect(chat.paths('GET')).toEqual(['103/reactions', '104/reactions']);
    view.show('cmt_3', false);
    view.show('cmt_3');
    view.show('cmt_4', false);
    await settle();
    expect(chat.paths('GET')).toHaveLength(2);
    window.dispatchEvent(new Event('focus'));
    await settle();
    expect(chat.paths('GET').slice(2)).toEqual(['103/reactions']);
    // Tried for the first comment, and never again.
    expect(chat.batches()).toHaveLength(2);
  });

  it('reads all comments in batches of up to 100 once one is in view, and again on focus', async () => {
    chat = new Chat();
    const view = stubObserver();
    const all = Array.from({ length: 120 }, (_, i) => 100 + i);
    for (const id of all) chat.groups[id] = [{ emoji: '👍', users: [`user-${id}`] }];
    mount(all.map((id, i) => notified(`cmt_${i}`, id)));
    await settle();
    expect(chat.calls).toEqual([]);

    view.show('cmt_3');
    await settle();
    expect(chat.batches().map((b) => b.length)).toEqual([100, 20]);
    expect(chat.batches().flat()).toEqual(all);
    // Each message has its own: one query, as there are many.
    expect(Array.from(el.querySelectorAll('void-reaction'), (p) => p.getAttribute('label'))).toEqual(all.map((id) => `👍 reacted by user-${id}`));
    expect(chat.paths('GET')).toEqual([]);
    for (const c of chat.calls.filter((x) => x.path === BATCH)) expect(c).toMatchObject({ method: 'POST', credentials: 'same-origin', cache: 'no-store', auth: false });

    view.show('cmt_110');
    await settle();
    expect(chat.batches()).toHaveLength(2);

    chat.groups[210] = [{ emoji: '✅', users: ['a'] }];
    window.dispatchEvent(new Event('focus'));
    await settle();
    expect(chat.batches()).toHaveLength(4);
    expect(pills(210)).toEqual(['✅ 1']);
    expect(chat.paths('GET')).toEqual([]);
  });

  it.each([404, 405])('reads the comments one by one when Chat answers a batch with %i', async (status) => {
    chat = new Chat();
    chat.refuse.batch = status;
    chat.groups = { 11: [{ emoji: '👍', users: ['a'] }], 12: [{ emoji: '🎉', users: ['kaz'] }] };
    mount([notified('cmt_1', 11), notified('cmt_2', 12)]);
    await settle();
    expect(pills(11)).toEqual(['👍 1']);
    expect(pills(12)).toEqual(['🎉 1*']);
    window.dispatchEvent(new Event('focus'));
    await settle();
    expect(chat.batches()).toEqual([[11, 12]]);
    expect(chat.paths('GET')).toEqual(['11/reactions', '12/reactions', '11/reactions', '12/reactions']);
  });

  it('shows nothing for the messages that a batch leaves out, and does not ask for them again', async () => {
    chat = new Chat();
    chat.groups = { 11: [{ emoji: '👍', users: ['a'] }], 12: [{ emoji: '🎉', users: ['a'] }] };
    chat.hidden.add(12);
    mount([notified('cmt_1', 11), notified('cmt_2', 12), notified('cmt_3', 13)]);
    await settle();
    expect(pills(11)).toEqual(['👍 1']);
    expect(bar(12)).toBeNull();
    expect(bar(13)).not.toBeNull();
    expect(el.querySelector('[data-comment="cmt_2"]')).not.toBeNull();
    expect(el.querySelector('void-banner')).toBeNull();
    expect(chat.batches()).toEqual([[11, 12, 13]]);
    expect(chat.paths('GET')).toEqual([]);

    // Access lost later: the reactions go too.
    chat.hidden.add(11);
    window.dispatchEvent(new Event('focus'));
    await settle();
    expect(bar(11)).toBeNull();
  });

  it.each([401, 403])('shows no reactions when Chat answers a batch with %i, without asking one by one', async (status) => {
    chat = new Chat();
    chat.refuse.batch = status;
    mount([notified('cmt_1', 11), notified('cmt_2', 12)]);
    await settle();
    expect(el.querySelector('[data-comment-reactions]')).toBeNull();
    expect(chat.batches()).toHaveLength(1);
    expect(chat.paths('GET')).toEqual([]);
  });

  it('keeps what was read while Chat is away', async () => {
    chat = new Chat();
    chat.groups = { 11: [{ emoji: '👍', users: ['a'] }] };
    mount([notified('cmt_1', 11), notified('cmt_2', 12)]);
    await settle();
    chat.refuse.batch = 502;
    window.dispatchEvent(new Event('focus'));
    await settle();
    expect(pills(11)).toEqual(['👍 1']);
    expect(chat.paths('GET')).toEqual([]);
  });

  it('asks the Chat of the new Fort after a switch, with batches again', async () => {
    chat = new Chat();
    chat.refuse.batch = 404;
    mount([notified('cmt_1', 11), notified('cmt_2', 12)]);
    await settle();
    expect(chat.paths('GET')).toHaveLength(2);
    dispose!();
    el.remove();

    const urls: string[] = [];
    mount([notified('cmt_1', 11), notified('cmt_2', 12)], '/forts/away/api/flow');
    const old = globalThis.fetch;
    vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
      if (!url.includes('/api/sharkfin')) return old(url, init);
      urls.push(url);
      const body = url.endsWith(BATCH) ? { messages: [{ message_id: '11', reactions: [{ emoji: '🚀', count: 1, users: ['kim'] }] }] } : { identity: { username: 'kim' } };
      return new Response(JSON.stringify(body));
    });
    await settle();
    expect(urls.sort()).toEqual(['/forts/away/api/sharkfin/api/v1/auth/session', `/forts/away/api/sharkfin${BATCH}`]);
    expect(pills(11)).toEqual(['🚀 1*']);
    expect(bar(12)).toBeNull();
  });
});
