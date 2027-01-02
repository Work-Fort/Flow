// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setAPIBase } from '../src/client';
import { Markdown } from '../src/components/markdown';
import { MentionProfileCard } from '../src/components/mention-profile-card';
import { formatLastSeen } from '../src/lib/datetime';
import { splitMentions } from '../src/lib/mentions';
import { loadViewer, lookupMention, resetPresence, sharkfinBase, viewerName, type MentionProfile } from '../src/lib/sharkfin-presence';
import { mockFetch, tick } from './helpers';

const CONNECTED = '/forts/main/api/sharkfin';
const open = () => new AbortController().signal;

/** Chat of one Fort, as `path after the base` -> answer. */
type Chat = Record<string, { status?: number; body?: unknown }>;
const SESSION = '/api/v1/auth/session';
const session = (username: string) => ({ body: { auth_method: 'oidc', identity: { id: '1', username } } });

function serve(base: string, chat: Chat) {
  return mockFetch((c) => (c.url.startsWith(base) ? chat[c.url.slice(base.length)] : undefined));
}

let disposers: (() => void)[] = [];
let sockets: ReturnType<typeof vi.fn>;

function show(text: string): HTMLElement {
  const host = document.createElement('div');
  document.body.append(host);
  disposers.push(render(() => <Markdown text={text} />, host), () => host.remove());
  flush();
  return host;
}

const chips = (el: Element) => [...el.querySelectorAll('[data-mention]')].map((c) => c.getAttribute('data-mention'));
const fire = (el: Element, name: string, type: 'void-open' | 'void-close') => {
  // Not registered in jsdom: the events the element sends in a browser.
  el.querySelector(`[data-mention="${name}"]`)!.closest('void-hover-card')!.dispatchEvent(new CustomEvent(type));
  flush();
};
const card = (el: Element) => el.querySelector('[data-profile]');

beforeEach(() => {
  sockets = vi.fn();
  vi.stubGlobal('WebSocket', sockets);
  setAPIBase('/forts/main/api/flow');
  resetPresence();
});

afterEach(() => {
  for (const d of disposers) d();
  disposers = [];
  expect(sockets).not.toHaveBeenCalled();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  setAPIBase('');
  resetPresence();
});

describe('TestMentionViewerIsolation', () => {
  const sam = { body: { username: 'sam', type: 'user', online: true } };

  it('keeps an answer for a short time, and asks for the viewer once', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    const calls = serve(CONNECTED, { [SESSION]: session('kaz'), '/api/v1/presence/sam': sam });
    await Promise.all([loadViewer(), loadViewer()]);
    await lookupMention('sam', open());
    await lookupMention('sam', open());
    expect(calls.map((c) => c.url)).toEqual([`${CONNECTED}${SESSION}`, `${CONNECTED}/api/v1/presence/sam`]);
    vi.setSystemTime(Date.now() + 16_000);
    await lookupMention('sam', open());
    await loadViewer();
    expect(calls).toHaveLength(3);
  });

  it('forgets the viewer and every answer when the Fort changes', async () => {
    serve(CONNECTED, { [SESSION]: session('kaz'), '/api/v1/presence/sam': sam });
    await loadViewer();
    expect(await lookupMention('sam', open())).toMatchObject({ kind: 'person' });
    setAPIBase('/forts/other/api/flow');
    const calls = serve('/forts/other/api/sharkfin', {});
    expect(await lookupMention('sam', open())).toEqual({ kind: 'none' });
    expect(viewerName()).toBeUndefined();
    expect(calls[0].url).toBe('/forts/other/api/sharkfin/api/v1/presence/sam');
  });

  it('drops answers that arrive after the Fort changed', async () => {
    const answers: ((r: Response) => void)[] = [];
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>((r) => answers.push(r))));
    const viewer = loadViewer();
    const profile = lookupMention('sam', open());
    setAPIBase('/forts/other/api/flow');
    resetPresence();
    answers[0](new Response(JSON.stringify(session('kaz').body)));
    answers[1](new Response(JSON.stringify(sam.body)));
    await viewer;
    expect(await profile).toEqual({ kind: 'none' });
    expect(viewerName()).toBeUndefined();
  });

  it('does not keep or show an answer that arrives after the card closed', async () => {
    const answers: ((r: Response) => void)[] = [];
    vi.stubGlobal('fetch', vi.fn((url: string) => (url.includes(SESSION) ? Promise.resolve(new Response('{}')) : new Promise<Response>((r) => answers.push(r)))));
    const el = show('@sam');
    fire(el, 'sam', 'void-open');
    fire(el, 'sam', 'void-close');
    fire(el, 'sam', 'void-open');
    answers[0](new Response(JSON.stringify({ ...sam.body, username: 'stale' })));
    await tick();
    expect(card(el)!.getAttribute('data-profile')).toBe('loading');
    answers[1](new Response(JSON.stringify(sam.body)));
    await tick();
    expect(card(el)!.textContent).toContain('sam');
    expect(card(el)!.textContent).not.toContain('stale');
  });

  it.each([401, 403])('forgets everything when Chat answers %i', async (status) => {
    const chat: Chat = { [SESSION]: session('kaz'), '/api/v1/presence/sam': sam, '/api/v1/presence/eve': { status } };
    const calls = serve(CONNECTED, chat);
    await loadViewer();
    await lookupMention('sam', open());
    chat[SESSION] = { status };
    expect(await lookupMention('eve', open())).toEqual({ kind: 'none' });
    await tick();
    expect(viewerName()).toBeUndefined();
    // A refusal is no reason to look further, or to ask again and again.
    expect(calls.some((c) => c.url.includes('/handles/'))).toBe(false);
    const before = calls.length;
    await loadViewer();
    expect(calls).toHaveLength(before);
    chat['/api/v1/presence/sam'] = { status: 404 };
    expect(await lookupMention('sam', open())).toEqual({ kind: 'none' });
  });
});

describe('TestMarkdownMentionJourney', () => {
  it('finds Chat beside Flow in every kind of Fort', () => {
    expect(sharkfinBase('/forts/main/api/flow')).toBe(CONNECTED);
    expect(sharkfinBase('/forts/flow/api/flow/')).toBe('/forts/flow/api/sharkfin');
    expect(sharkfinBase('/api/flow')).toBe('/api/sharkfin');
    expect(sharkfinBase('')).toBeNull();
    expect(sharkfinBase('/api/workflow')).toBeNull();
  });

  it('takes only whole names', () => {
    const names = (s: string) => splitMentions(s).flatMap((x) => ('mention' in x ? [x.mention] : []));
    expect(names('@a, (@b-c) "@d_e" @f. @g\'s [@h]: @i!')).toEqual(['a', 'b-c', 'd_e', 'f', 'g', 'h', 'i']);
    expect(names('a@b.com @scope/pkg @scope/pkg@1.0 @example.com x/@y @a@b @ @- npm@latest')).toEqual([]);
    expect(splitMentions('hi @a.')).toEqual([{ text: 'hi ' }, { mention: 'a' }, { text: '.' }]);
  });

  it('highlights names in text, but not in links, code, addresses and packages', () => {
    serve(CONNECTED, {});
    const text =
      '# For @head\n\n@start and **@bold**, _@em_\n@line\n\n- @item\n\n> @quote\n\n| a |\n|---|\n| @cell |\n\n' +
      '[see @link](https://example.com) [**@deep**](https://example.com) https://example.com/@url `@code` `npm`@latest a@b.com <mailto:x@y.com> @scope/pkg\n\n```\n@fence\n```';
    const el = show(text);
    expect(chips(el)).toEqual(['head', 'start', 'bold', 'em', 'line', 'item', 'quote', 'cell']);
    expect(el.querySelector('a [data-mention], code [data-mention]')).toBeNull();
    expect(el.textContent).toContain('@start and @bold, @em');
  });

  it('marks only the viewer, and asks nothing else before a card opens', async () => {
    const calls = serve(CONNECTED, { [SESSION]: session('kaz') });
    const el = show('@kaz @sam @kaz-lead @flow');
    expect(el.querySelector('.flow-mention--self')).toBeNull();
    await tick();
    flush();
    expect([...el.querySelectorAll('.flow-mention--self')].map((c) => c.textContent)).toEqual(['@kaz']);
    expect(calls.map((c) => c.url)).toEqual([`${CONNECTED}${SESSION}`]);
  });

  const SEEN = '2026-12-30T10:00:00Z';
  const people: [string, string, Chat, string[], string[]][] = [
    ['a person', 'sam', { '/api/v1/presence/sam': { body: { username: 'sam', type: 'user', online: true, state: 'idle', last_seen: SEEN } } }, ['sam', 'user', 'Away', 'Last seen'], ['Holds', 'Model', 'Harness']],
    ['an agent', 'dev', { '/api/v1/presence/dev': { body: { username: 'dev', type: 'agent', online: true, state: 'working', work_item: 'wi_9' } } }, ['dev', 'agent', 'Working', 'wi_9'], ['Online', 'Last seen']],
    ['an agent without a state', 'dev', { '/api/v1/presence/dev': { body: { username: 'dev', type: 'agent', online: true } } }, ['agent', 'Idle'], ['Online', 'Working']],
    ['an agent that starts', 'dev', { '/api/v1/presence/dev': { body: { username: 'dev', type: 'agent', state: 'waking' } } }, ['agent', 'Waking'], ['Offline']],
    ['an idle service', 'ci', { '/api/v1/presence/ci': { body: { username: 'ci', type: 'service', online: true, state: 'idle' } } }, ['bot', 'Online'], ['Away', 'Idle']],
    ['a held role', 'hive', { '/api/v1/presence/hive': { body: { username: 'hive-lead', type: 'agent', resolved_handle: 'hive' } } }, ['hive-lead', 'agent', 'Holds @hive', 'Offline'], []],
    ['a role nobody holds', 'design', { '/api/v1/handles/design': { body: { slug: 'design', mode: 'exclusive' } } }, ['@design', 'Nobody holds this role right now'], ['Offline']],
    ['a group', 'team', { '/api/v1/handles/team': { body: { slug: 'team', mode: 'broadcast', members: ['ann', 'bob'] } } }, ['@team', 'Group', '2 members'], ['ann', 'Offline']],
  ];
  it.each(people)('shows %s', async (_, name, chat, has, hasNot) => {
    for (const base of ['/forts/main/api', '/api']) {
      setAPIBase(`${base}/flow`);
      resetPresence();
      const calls = serve(`${base}/sharkfin`, chat);
      const el = show(`@${name}`);
      fire(el, name, 'void-open');
      expect(card(el)!.textContent).toBe(`@${name}Loading…`);
      await tick();
      flush();
      for (const t of has) expect(card(el)!.textContent).toContain(t);
      for (const t of hasNot) expect(card(el)!.textContent).not.toContain(t);
      expect(calls.every((c) => c.url.startsWith(`${base}/sharkfin/api/v1/`))).toBe(true);
      fire(el, name, 'void-close');
      expect(card(el)).toBeNull();
    }
  });

  const silent: [string, () => void][] = [
    ['an unknown or hidden name', () => void serve(CONNECTED, {})],
    ['a role whose holder is not shown', () => void serve(CONNECTED, { '/api/v1/handles/x': { body: { slug: 'x', mode: 'exclusive', holder: 'secret' } } })],
    ['401', () => void serve(CONNECTED, { '/api/v1/presence/x': { status: 401 } })],
    ['403', () => void serve(CONNECTED, { '/api/v1/presence/x': { status: 403 } })],
    ['a failing Chat', () => void serve(CONNECTED, { '/api/v1/presence/x': { status: 502 } })],
    ['an answer that is not JSON', () => vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('<html>'))))],
    ['no connection', () => vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new TypeError('offline'))))],
    ['no Chat beside Flow', () => { serve('', {}); setAPIBase(''); resetPresence(); }],
  ];
  it.each(silent)('says the same for %s', async (_, arrange) => {
    arrange();
    const el = show('@x');
    fire(el, 'x', 'void-open');
    await tick();
    flush();
    expect(card(el)!.outerHTML.replace(/<!--.*?-->/g, '')).toBe(
      '<div class="flow-profile-card" data-profile="none"><span class="flow-profile-card__name">@x</span><div class="flow-profile-card__muted">No details available</div></div>'
    );
  });

  it('shows what Chat answers as text, never as markup', async () => {
    const evil = '<img src=x onerror=alert(1)>';
    serve(CONNECTED, { '/api/v1/presence/x': { body: { username: evil, type: evil, online: true, work_item: evil, resolved_handle: evil } } });
    const el = show('@x');
    fire(el, 'x', 'void-open');
    await tick();
    flush();
    expect(el.querySelector('img, script')).toBeNull();
    expect(card(el)!.textContent!.split(evil)).toHaveLength(4);
  });

  it('has rows for the model and harness only when they are known', () => {
    const rows = (profile: MentionProfile) => {
      const host = document.createElement('div');
      disposers.push(render(() => <MentionProfileCard name="dev" profile={profile} />, host));
      flush();
      return [...host.querySelectorAll('dt, dd')].map((d) => d.textContent);
    };
    const dev = { kind: 'person', username: 'dev', type: 'agent', online: true, state: 'working' } as const;
    expect(rows(dev)).toEqual([]);
    expect(rows({ ...dev, model: 'claude-opus-5-6' })).toEqual(['Model', 'claude-opus-5-6']);
  });
});

describe('formatLastSeen', () => {
  it('uses words for the last hour, today and yesterday', () => {
    const opts = { now: new Date('2027-01-01T12:00:00Z'), timeZone: 'UTC', locale: 'en-US', hourCycle: 'h23' } as const;
    const at = (iso: string) => formatLastSeen(new Date(iso), opts);
    expect(at('2027-01-01T11:59:40Z')).toBe('just now');
    expect(at('2027-01-01T12:00:30Z')).toBe('just now');
    expect(at('2027-01-01T11:40:00Z')).toBe('20 minutes ago');
    expect(at('2027-01-01T08:05:00Z')).toBe('today at 08:05');
    expect(at('2026-12-31T16:20:00Z')).toBe('yesterday at 16:20');
    expect(at('2026-12-30T16:20:00Z')).toBe('Dec 30, 2026, 16:20');
  });
});
