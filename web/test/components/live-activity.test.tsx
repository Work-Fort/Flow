// SPDX-License-Identifier: Apache-2.0
// Comments, files and moves of others show up while an item is open.
import { render } from '@solidjs/web';
import { createSignal, flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { QuickView } from '../../src/components/quick-view';
import { WorkItemActivity } from '../../src/components/work-item-activity';
import { resetDrafts } from '../../src/lib/item-drafts';
import { createEventParser } from '../../src/lib/instance-events';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const AT = '2026-12-18T10:00:00Z';
const directory = { available: true, principals: [{ kind: 'agent', principal: 'agt_dev', username: 'flow-dev', display_name: 'Flow Dev', enabled: true }] };
const comment = (id: string, over: Record<string, unknown> = {}) => ({
  id, work_item_id: 'wi_1', author_principal: 'agt_dev', body: `body ${id}`, attachment_ids: [], kind: 'comment', created_at: AT, deleted: false, ...over,
});
const file = (id: string, sig: string, over: Record<string, unknown> = {}) => ({
  id, work_item_id: 'wi_1', filename: `${id}.png`, content_type: 'image/png', size_bytes: 1, source: 'upload', created_at: AT,
  url: `/media/${id}?sig=${sig}`, url_expires_at: '2099-01-01T00:00:00Z', ...over,
});

interface Stream {
  url: string;
  signal: AbortSignal;
  send: (text: string) => void;
  hint: (item: string, event: string) => void;
  end: () => void;
}

let server: { comments: unknown[]; attachments: unknown[]; approvals: unknown[]; history: unknown[]; eventsStatus: number; commentsStatus: number };
let streams: Stream[];
let calls: Call[];
let el: HTMLElement;
let dispose: (() => void) | undefined;

function serve() {
  server = { comments: [comment('cmt_1')], attachments: [], approvals: [], history: [], eventsStatus: 200, commentsStatus: 200 };
  streams = [];
  calls = mockFetch((c) => {
    const path = c.url.replace(/^\/v1\//, '');
    if (path === 'items/wi_1') return { body: { id: 'wi_1', instance_id: 'ins/1', title: 'Item', current_step_id: 'stp_a', priority: 'normal', fields: {}, created_at: AT, updated_at: AT } };
    if (path === 'instances/ins%2F1') return { body: { id: 'ins/1', template_id: 'tpl_1', name: 'Flow' } };
    if (path === 'items/wi_1/comments' && c.method === 'POST') {
      const made = comment('cmt_mine', { body: (c.body as { body: string }).body });
      server.comments = [...server.comments, made];
      streams.at(-1)!.hint('wi_1', 'comment.created');
      return { status: 201, body: made };
    }
    const list = path.match(/^items\/wi_1\/(comments|attachments|approvals|history)$/)?.[1] as 'comments' | undefined;
    if (list === 'comments' && server.commentsStatus !== 200) return { status: server.commentsStatus };
    return list && { body: server[list] };
  });
  const answer = globalThis.fetch;
  vi.stubGlobal('fetch', (url: string, init?: RequestInit) => {
    if (!url.endsWith('/events')) return answer(url, init);
    if (server.eventsStatus !== 200) {
      streams.push({ url } as Stream);
      return Promise.resolve(new Response('', { status: server.eventsStatus }));
    }
    const signal = init!.signal!;
    let out!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (c) => void (out = c) });
    signal.addEventListener('abort', () => out.error(signal.reason));
    const send = (text: string) => out.enqueue(new TextEncoder().encode(text));
    streams.push({ url, signal, send, end: () => out.close(), hint: (item, event) => send(`event: ${event}\ndata: {"item_id":"${item}","event":"${event}"}\n\n`) });
    send(': connected\n\n');
    return Promise.resolve(new Response(body, { status: 200 }));
  });
}

const reads = (what: string) => calls.filter((c) => c.method === 'GET' && c.url === `/v1/items/wi_1/${what}`).length;
const text = () => el.querySelector('[data-timeline-list]')!.textContent!;
const composer = () => el.querySelector('void-compose-input[name="comment"]') as HTMLElement & { value: string };
/** Past the gathering of events, and the reading after it. */
const settle = async () => {
  await tick(160);
  flush();
};

async function mount(ui: () => unknown) {
  el = document.createElement('div');
  document.body.append(el);
  dispose = render(ui as never, el);
  await settle();
}
const quickView = () => mount(() => <QuickView itemId="wi_1" directory={directory} detailHref={(id) => `/${id}`} onOpenDetail={() => {}} onClose={() => {}} onChanged={() => {}} />);
const fullPage = () =>
  mount(() => <WorkItemActivity itemId="wi_1" instanceId="ins/1" version="v1" directory={directory} stepName={(id) => id} stepColor={() => 'info'} />);

afterEach(() => {
  dispose?.();
  dispose = undefined;
  el?.remove();
  resetDrafts();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe.each([['the quick view', quickView], ['the full page', fullPage]])('live activity in %s', (_name, open) => {
  it('shows a new comment and keeps what is being written, with the focus', async () => {
    serve();
    await open();
    expect(streams.map((s) => s.url)).toEqual(['/v1/instances/ins%2F1/events']);
    const box = composer();
    box.tabIndex = 0;
    box.focus();
    input(box, 'half a thought');
    const first = el.querySelector('[data-comment="cmt_1"]');

    server.comments = [comment('cmt_1'), comment('cmt_2', { body: 'The agent answers' })];
    streams[0].hint('wi_1', 'comment.created');
    await settle();

    expect(text()).toContain('The agent answers');
    expect(el.querySelector('[data-comment="cmt_1"]')).toBe(first);
    expect(composer()).toBe(box);
    expect(box.value).toBe('half a thought');
    expect(document.activeElement).toBe(box);
    click(el.querySelector('[data-action="post-comment"]'));
    await settle();
    expect(calls.find((c) => c.method === 'POST')!.body).toMatchObject({ body: 'half a thought' });
    // Its own event and the answer bring the same comment.
    expect(el.querySelectorAll('[data-comment="cmt_mine"]')).toHaveLength(1);
  });

  it('closes the stream when it goes, and does not connect again', async () => {
    vi.spyOn(Math, 'random').mockReturnValue(0);
    serve();
    await open();
    dispose!();
    dispose = undefined;
    expect(streams[0].signal.aborted).toBe(true);
    const before = calls.length;
    await tick(700);
    expect(streams).toHaveLength(1);
    expect(calls).toHaveLength(before);
  });
});

describe('live activity', () => {
  it('shows edits and deletions', async () => {
    serve();
    await fullPage();
    server.comments = [comment('cmt_1', { body: 'Second thoughts', edited_at: AT })];
    streams[0].hint('wi_1', 'comment.updated');
    await settle();
    expect(text()).toContain('Second thoughts');
    server.comments = [comment('cmt_1', { body: '', deleted: true })];
    streams[0].hint('wi_1', 'comment.deleted');
    await settle();
    expect(text()).toContain('[deleted]');
  });

  it('reads only what an event is about, once for a burst, and nothing for other items', async () => {
    serve();
    await fullPage();
    const counts = () => ['comments', 'attachments', 'approvals', 'history'].map(reads);
    const start = counts();
    streams[0].hint('wi_2', 'comment.created');
    streams[0].hint('wi_2', 'item.entered_step');
    await settle();
    expect(counts()).toEqual(start);

    for (let i = 0; i < 20; i++) streams[0].hint('wi_1', 'comment.created');
    await settle();
    expect(counts()).toEqual([start[0] + 1, start[1], start[2], start[3]]);
    streams[0].hint('wi_1', 'attachment.deleted');
    await settle();
    expect(counts()).toEqual([start[0] + 1, start[1] + 1, start[2], start[3]]);
    for (const event of ['gate.approved', 'item.entered_step', 'something.new']) {
      const before = counts();
      streams[0].hint('wi_1', event);
      await settle();
      expect(counts()).toEqual(before.map((n) => n + 1));
    }
  });

  it('shows new files without loading the ones there again', async () => {
    serve();
    server.attachments = [file('att_1', 'a'), file('att_old', 'a', { url_expires_at: '2020-01-01T00:00:00Z' })];
    await fullPage();
    const src = (id: string) => el.querySelector(`[data-attachment="${id}"] img`)?.getAttribute('src');
    const img = el.querySelector('[data-attachment="att_1"] img');
    server.attachments = [file('att_1', 'b'), file('att_old', 'b'), file('att_2', 'b')];
    streams[0].hint('wi_1', 'attachment.created');
    await settle();
    expect(el.querySelector('[data-attachment="att_1"] img')).toBe(img);
    expect([src('att_1'), src('att_old'), src('att_2')]).toEqual(['/media/att_1?sig=a', '/media/att_old?sig=b', '/media/att_2?sig=b']);
  });

  it('reads everything after it connected again', async () => {
    vi.spyOn(Math, 'random').mockReturnValue(0);
    serve();
    await fullPage();
    const before = ['comments', 'attachments', 'approvals', 'history'].map(reads);
    server.comments = [comment('cmt_1'), comment('cmt_missed', { body: 'Said meanwhile' })];
    streams[0].end();
    await tick(200);
    expect(streams).toHaveLength(1);
    await tick(500);
    flush();
    expect(streams).toHaveLength(2);
    expect(text()).toContain('Said meanwhile');
    expect(['comments', 'attachments', 'approvals', 'history'].map(reads)).toEqual(before.map((n) => n + 1));
  });

  it('tries a failed reading again and keeps what is shown', async () => {
    serve();
    await fullPage();
    server.commentsStatus = 500;
    streams[0].hint('wi_1', 'comment.created');
    await settle();
    expect(text()).toContain('body cmt_1');
    server.commentsStatus = 200;
    server.comments = [comment('cmt_1'), comment('cmt_2')];
    await tick(1100);
    flush();
    expect(text()).toContain('body cmt_2');
  });

  it.each([[403, 1], [404, 1], [503, 2]])('after %i connects %i time(s)', async (status, times) => {
    vi.spyOn(Math, 'random').mockReturnValue(0);
    serve();
    server.eventsStatus = status;
    await fullPage();
    await tick(600);
    expect(streams).toHaveLength(times);
  });

  it('follows the instance the item is in', async () => {
    serve();
    const [instance, setInstance] = createSignal<string | undefined>(undefined);
    await mount(() => <WorkItemActivity itemId="wi_1" instanceId={instance()} version="v1" directory={directory} stepName={(id) => id} stepColor={() => 'info'} />);
    expect(streams).toHaveLength(0);
    setInstance('ins_a');
    await settle();
    setInstance('ins_b');
    await settle();
    expect(streams.map((s) => [s.url, s.signal.aborted])).toEqual([['/v1/instances/ins_a/events', true], ['/v1/instances/ins_b/events', false]]);
  });
});

it('reads events that come in pieces', () => {
  const got: string[] = [];
  const feed = createEventParser((d) => got.push(d));
  for (const chunk of [': connected\n\nevent: a\nda', 'ta: {"x":1}\r\n', '\r\n: keepalive\n\n', 'data: one\ndata:two\n\ndata: unfinished']) feed(chunk);
  expect(got).toEqual(['{"x":1}', 'one\ntwo']);
});
