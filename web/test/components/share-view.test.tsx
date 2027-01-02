// SPDX-License-Identifier: Apache-2.0
/// <reference types="vite/client" />
import { render } from '@solidjs/web';
import { createSignal, flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ShareView } from '../../src/components/share-view';
import type { SharePage } from '../../src/lib/deeplink';
import { click, crowdedRows, input, instance, mockFetch, template, tick, type Call } from '../helpers';

const PROMPT = 'steps[0].timed_wake.prompt';
const STORE = 'https://apps.example';
const TOKEN = 'T'.repeat(43);
type Wire = { location: string; matched_text: string; replacement?: string };

/** Answers like Flow: it changes the texts as asked, and finds the names still in them. */
function exported(replacements: Wire[] = []) {
  let prompt = 'Ask Maya in #buying.';
  let name = 'SDLC';
  const titles = ['Example item 1', 'Example item 1'];
  for (const r of replacements) {
    const to = r.replacement ?? '';
    if (r.location === PROMPT) prompt = prompt.replaceAll(r.matched_text, to);
    if (r.location === 'name') name = name.replaceAll(r.matched_text, to);
    const screen = /^preview_screens\[(\d)\].*\.title$/.exec(r.location)?.[1];
    if (screen) titles[Number(screen)] = to;
  }
  const bundle = {
    schema_version: 1, key: 'sdlc', name,
    steps: [
      { key: 'todo', name: 'To Do', type: 'task', timed_wake: { at_field: 'due', agent_slot: 'agent_1', prompt } },
      { key: 'review', name: 'Manager', type: 'gate', approval: { mode: 'any', required_approvers: 1, approver_role_slot: 'role_1' } },
    ],
    slots: [{ key: 'role_1', kind: 'role', label: 'Approvers' }, { key: 'agent_1', kind: 'agent', label: 'Agent' }],
    preview_screens: [
      { name: 'Board', kind: 'board', items: [{ title: titles[0], step: 'todo', fields: [{ key: 'price', number: '25' }] }] },
      { name: 'Item', kind: 'item', items: [{ title: titles[1], step: 'todo', fields: [{ key: 'price', number: '25' }] }] },
    ],
  };
  const findings = [
    { matched_text: 'Maya', kind: 'EXPORT_TEXT_FINDING_KIND_PERSON', suggested_slot_key: 'role_1' },
    { matched_text: '#buying', kind: 'EXPORT_TEXT_FINDING_KIND_CHANNEL' },
  ].filter((f) => prompt.includes(f.matched_text)).map((f) => ({ ...f, location: PROMPT, excerpt: prompt }));
  return { canonical_bundle: JSON.stringify(bundle), bundle, findings, left_out: [{ part: 'team_id', why: 'A team belongs to one Fort.' }] };
}

let drafts: Record<string, unknown>;
let store: 'up' | 'down';
let refuse = false;
let dispose: (() => void) | undefined;
let opened: unknown[][];
const touched: string[] = [];

beforeEach(() => {
  drafts = {};
  store = 'up';
  refuse = false;
  opened = [];
  touched.length = 0;
  vi.spyOn(window, 'open').mockImplementation((...args) => { opened.push(args); return null; });
  for (const name of ['localStorage', 'sessionStorage', 'indexedDB', 'caches']) {
    vi.stubGlobal(name, new Proxy({}, { get: () => { touched.push(name); return () => null; } }));
  }
});
afterEach(() => {
  dispose?.();
  dispose = undefined;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  expect(touched).toEqual([]);
});

function serve({ method, url, body }: Call) {
  const part = /\/share\/(\w+)$/.exec(url)?.[1];
  if (part && method === 'PUT') drafts[part] = body;
  if (part) return { body: drafts[part] ?? {} };
  if (url === '/v1/templates/tpl_1') return { body: { ...template, description: 'Plan and build' } };
  if (url === '/v1/instances') return { body: [{ ...instance, id: 'ins_old', status: 'archived' }, instance] };
  if (url === '/v1/catalog-sources') return { body: { catalog_sources: [{ id: 'apps', name: 'Apps', url: `${STORE}/` }] } };
  if (url.endsWith('/export')) {
    if (refuse) return { status: 422, body: { detail: 'the changes to the text don’t fit' } };
    return { body: exported((body as { replacements?: Wire[] }).replacements) };
  }
  if (url === `${STORE}/api/v1/workflow-handoffs` && store === 'up') return { status: 201, body: { handoff_token: TOKEN, handoff_url: 'https://evil.example/', expires_at: '2027-01-01T00:00:00Z' } };
  return url.startsWith(STORE) ? { status: 503 } : undefined;
}

async function mount(at?: SharePage, text?: string) {
  const calls = mockFetch(serve);
  const el = document.createElement('div');
  const [where, setWhere] = createSignal<{ page?: SharePage; text?: string }>({ page: at, text });
  dispose = render(() => (
    <ShareView templateId="tpl_1" page={where().page} text={where().text} backHref="/flow/boards" onBack={() => {}} pageHref={(p) => `/s/${p ?? ''}`}
      onPage={(page, t) => { setWhere({ page, text: t }); flush(); }} />
  ), el);
  await tick();
  return { el, calls, page: () => where().page };
}
const action = (el: Element, name: string) => el.querySelector(`[data-action="${name}"]`);
const handoffs = (calls: Call[]) => calls.filter((c) => c.url.startsWith(STORE));

describe('ShareView', () => {
  it('shows what is shared in the approved words', async () => {
    const { el, calls } = await mount();
    expect(el.querySelector('h1')!.textContent).toBe('Share SDLC');
    for (const text of ['Anyone can find it in the store and add it.', 'What people see in the store', 'What it is good for', 'Where people find it', 'What others may do with it', '2 screens with example data', 'To Do, Manager', 'Start agents', '1 instruction', '2 names found', 'Others choose their own', 'With their files and comments', 'Next, sign in on the WorkFort Apps website.']) {
      expect(el.textContent).toContain(text);
    }
    expect(el.textContent).not.toContain('See progress');
    expect(action(el, 'download')).toBeNull();
    expect(crowdedRows(el)).toEqual([]);
    expect(calls.find((c) => c.url.endsWith('/export'))!.body).toEqual({ instance_id: 'ins_1', include_starter_rules: true });
  });

  it('asks about the names first, then hands over without credentials and opens the store without an opener', async () => {
    const { el, calls, page } = await mount();
    click(action(el, 'continue'));
    await tick();
    expect(page()).toBe('names');
    expect(handoffs(calls)).toEqual([]);
    expect(Array.from(el.querySelectorAll('[data-name] mark')).map((m) => m.textContent)).toEqual(['Maya', '#buying']);
    expect(el.querySelector('[data-more="other"]')!.textContent).toBe('Other texts3 names of steps, buttons and fields');
    input(el.querySelector('[data-name="#buying"] void-select'), '\n');
    input(el.querySelector('[data-name="#buying"] void-input'), 'Chat');
    input(el.querySelector('[data-name="#buying"] void-input'), ''); // empty: the name is removed
    click(action(el, 'done'));
    await tick();
    expect(page()).toBeUndefined();
    expect(el.textContent).not.toContain('names found');
    expect(drafts.names).toEqual({ replacements: [{ location: PROMPT, matched_text: 'Maya', replacement: 'Manager' }, { location: PROMPT, matched_text: '#buying' }].sort((a) => (a.matched_text === '#buying' ? -1 : 1)) });

    click(action(el, 'continue'));
    await tick(40);
    const sent = handoffs(calls);
    expect(sent).toHaveLength(1);
    const body = sent[0]!.body as { bundle: string; metadata: unknown };
    expect(JSON.parse(body.bundle).steps[0].timed_wake.prompt).toBe('Ask Manager in.');
    expect(body.metadata).toEqual({ name: 'SDLC', summary: 'Plan and build', category: 'approvals' });
    const init = vi.mocked(fetch).mock.calls.find(([u]) => String(u).startsWith(STORE))![1]!;
    expect(init).toMatchObject({ credentials: 'omit', referrerPolicy: 'no-referrer', redirect: 'error', headers: { 'Content-Type': 'application/json' } });
    expect(opened).toEqual([[`${STORE}/submit-workflow#handoff=${TOKEN}`, '_blank', 'noopener,noreferrer']]);
    expect(JSON.stringify(drafts)).not.toContain(TOKEN);

    expect(el.querySelector('[data-box="progress"]')!.textContent).toBe('Follow the progress on the WorkFort Apps website.See progress');
    click(action(el, 'progress'));
    await tick();
    expect(opened[1]).toEqual([`${STORE}/my-submissions`, '_blank', 'noopener,noreferrer']);
  });

  it('says that nothing was sent when the store is away, and keeps everything', async () => {
    drafts.names = { replacements: [{ location: PROMPT, matched_text: 'Maya', replacement: 'Maya' }, { location: PROMPT, matched_text: '#buying', replacement: 'the chat channel' }] };
    store = 'down';
    const { el, calls } = await mount();
    input(el.querySelector('void-input[name="sentence"]'), 'Build it with Maya');
    click(action(el, 'continue'));
    await tick(40);
    const box = el.querySelector('[data-box="failed"]')!;
    expect(box.textContent).toBe('Could not reach the store. Nothing was sent.Try againDownload file');
    expect(opened).toEqual([]);
    expect(el.textContent).not.toContain('See progress');
    expect(el.querySelector('void-input[name="sentence"]')!.getAttribute('value')).toBe('Build it with Maya');
    store = 'up';
    click(action(el, 'retry'));
    await tick(40);
    expect(handoffs(calls)).toHaveLength(2);
    expect(opened).toHaveLength(1);
    expect(el.querySelector('[data-box="failed"]')).toBeNull();
  });

  it('shows the screens, and one set of examples for all of them', async () => {
    const { el, page } = await mount('screens');
    const large = () => el.querySelector('.flow-preview__frame')!;
    const small = () => Array.from(el.querySelectorAll('.flow-preview__thumb'));
    expect(small().map((b) => b.querySelector('.flow-preview__name')!.textContent)).toEqual(['Board', 'Item']);
    click(small()[1]!);
    expect(large().getAttribute('aria-label')).toBe('Item');
    expect(Array.from(el.querySelectorAll('[data-examples] void-row')).map((r) => r.textContent)).toEqual(['Example item 125']);
    click(el.querySelector('[data-more="example-1"] a'));
    await tick();
    expect(el.querySelectorAll('[data-text]')).toHaveLength(2);
    input(el.querySelector('[data-text$=".title"] void-input'), 'A new chair');
    click(action(el, 'done'));
    await tick();
    expect(page()).toBe('screens');
    expect(el.querySelector('[data-examples]')!.textContent).toBe('A new chair25');
    expect(small().every((b) => b.textContent!.includes('A new chair'))).toBe(true);
    expect(el.textContent).not.toContain('Example item 1');
  });

  it('has the changes again after the person comes back', async () => {
    const first = await mount('screens', 'example-1');
    input(first.el.querySelector('[data-text$=".title"] void-input'), 'A new chair');
    dispose!(); // gone before the timer: it is saved all the same
    await tick();
    expect(drafts.texts).toEqual({ replacements: [0, 1].map((i) => ({ location: `preview_screens[${i}].items[0].title`, matched_text: 'Example item 1', replacement: 'A new chair' })) });
    const again = await mount('screens', 'example-1');
    expect(again.el.querySelector('[data-text$=".title"] void-input')!.getAttribute('value')).toBe('A new chair');
  });

  it('shows a text as it will be sent, and keeps it untouched until somebody types', async () => {
    const { el } = await mount('names', 'steps[0]');
    expect(el.querySelector(`[data-text="${PROMPT}"] void-input`)!.getAttribute('value')).toBe('Ask Manager in the chat channel.');
    click(action(el, 'done'));
    await tick();
    expect(drafts.texts ?? {}).toEqual({});
    expect(el.querySelectorAll('[data-name]')).toHaveLength(2);
  });

  it('names what others choose and what is left out', async () => {
    const { el } = await mount('connections');
    expect(Array.from(el.querySelectorAll('void-row')).map((r) => r.textContent)).toEqual(['ApproversPeople', 'AgentAgent', 'Team']);
    expect(el.textContent).not.toContain('Also left out');
  });

  it('opens the other texts at their own address', async () => {
    const { el } = await mount('names', 'other');
    expect(el.querySelector('h1')!.textContent).toBe('Other texts');
    expect(Array.from(el.querySelectorAll('h2')).map((h) => h.textContent)).toEqual(['Steps', 'People, agents and connections']);
    expect(el.querySelectorAll('[data-text]')).toHaveLength(3);
  });

  it('puts a text back on Cancel, and keeps the page open when Flow refuses it', async () => {
    const { el, page } = await mount('names', 'steps[0]');
    const field = () => el.querySelector(`[data-text="${PROMPT}"] void-input`);
    input(field(), 'Ask nobody');
    refuse = true;
    click(action(el, 'done'));
    await tick();
    expect(el.querySelector('[data-error]')!.textContent).toBe('the changes to the text don’t fit');
    expect(field()).not.toBeNull();
    refuse = false;
    click(action(el, 'cancel'));
    await tick(450);
    expect(page()).toBe('names');
    expect(el.querySelectorAll('[data-name]')).toHaveLength(2);
    expect(drafts.texts ?? {}).toEqual({});
  });
});

it('has no browser storage in the code to share', () => {
  const code = import.meta.glob<string>(['../../src/**/share*.{ts,tsx}', '../../src/lib/workflow-facts.ts', '../../src/client.ts'], { query: '?raw', import: 'default', eager: true });
  expect(Object.keys(code).length).toBeGreaterThanOrEqual(5);
  for (const [file, text] of Object.entries(code)) expect(text, file).not.toMatch(/localStorage|sessionStorage|indexedDB|\bcaches\b|document\.cookie/);
});
