// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TemplateSetup } from '../../src/components/template-setup';
import { resetPrincipalsCache } from '../../src/stores/principals';
import type { Template } from '../../src/stores/templates';
import { click, crowdedRows, input, mockFetch, tick, type Call } from '../helpers';
import { purchases } from '../purchases';

let dispose: (() => void) | undefined;
beforeEach(() => resetPrincipalsCache());
afterEach(() => {
  dispose?.();
  vi.unstubAllGlobals();
});

const ANSWERS: Record<string, unknown> = {
  '/v1/instances': [],
  '/v1/principals': {
    available: true,
    principals: [
      { kind: 'user', principal: 'usr_1', username: 'maya', display_name: 'Maya Chen', enabled: true },
      { kind: 'agent', principal: 'agt_1', username: 'office-helper', display_name: 'office-helper', enabled: true },
    ],
  },
  '/forts/main/api/hive/v1/teams': [{ ID: 'team_1', Name: 'office', DisplayName: 'Office' }],
  '/forts/main/api/hive/v1/roles': [{ ID: 'role_1', Name: 'Finance' }],
  '/forts/main/api/sharkfin/api/v1/channels': [{ name: 'purchases' }, { name: 'old', archived: true }],
  '/forts/main/api/combine/api/v1/repos': [{ name: 'shop', upstream_url: 'https://github.com/acme/shop', default_branch: 'main' }],
  '/forts/main/api/nexus/v1/job-format': { builds: [{ name: 'price-check', repos: { shop: 'https://example.com/shop' }, refs: ['feat/*'] }] },
};

type Override = Record<string, { status?: number; body?: unknown }>;

async function mount(template: Template = purchases(), override: Override = {}) {
  const calls = mockFetch((c: Call) => {
    const o = override[`${c.method} ${c.url}`];
    if (o) return o;
    if (c.method === 'PATCH') return { body: template };
    if (c.method === 'POST') return { status: 201, body: { id: 'ins_new' } };
    if (c.url === '/v1/templates/purchases') return { body: template };
    return c.url in ANSWERS ? { body: ANSWERS[c.url] } : undefined;
  });
  const started: string[] = [];
  const left = vi.fn();
  const el = document.createElement('div');
  dispose = render(() => <TemplateSetup templateId="purchases" fort="main" boardsHref="/forts/main/flow/boards" onLeave={left} onStarted={(id) => started.push(id)} />, el);
  await tick();
  return { el, calls, started, left, override };
}

const field = (el: Element, name: string) => el.querySelector(`[name="${name}"]`);
const rows = (el: Element) => Array.from(el.querySelectorAll('[data-row]')).map((r) => r.getAttribute('data-row'));
const options = (el: Element, name: string) => Array.from(field(el, name)!.querySelectorAll('void-option')).map((o) => o.textContent);
const marked = (el: Element) =>
  Array.from(el.querySelectorAll('[data-row]'))
    .filter((r) => r.querySelector('void-field')!.getAttribute('error'))
    .map((r) => r.getAttribute('data-row'));
const hint = (el: Element, row: string) => el.querySelector(`[data-row="${row}"] void-field`)!.getAttribute('error');
const act = (el: Element, name: string) => click(el.querySelector(`[data-action="${name}"]`));
const writes = (calls: Call[]) => calls.filter((c) => c.method !== 'GET');

function chooseAll(el: Element) {
  input(field(el, 'team'), 'team_1');
  input(field(el, 'slot-manager'), 'person:usr_1');
  input(field(el, 'slot-finance'), 'role:role_1');
  input(field(el, 'slot-buyer'), 'agent:agt_1');
  input(field(el, 'slot-news'), 'purchases');
  input(field(el, 'repository'), 'shop');
}

describe('TemplateSetup', () => {
  it('asks for what the workflow declares, in its words', async () => {
    const { el } = await mount();
    expect(el.querySelector('h1')!.textContent).toBe('Set up Purchases');
    expect(Array.from(el.querySelectorAll('h2')).map((h) => h.textContent)).toEqual(['Who decides', 'Agents', 'Connections']);
    expect(rows(el)).toEqual(['name', 'team', 'slot-manager', 'slot-finance', 'slot-buyer', 'slot-news', 'repository', 'slot-checks']);
    expect(el.querySelector('[data-row="slot-manager"]')!.textContent).toContain('Says yes or no to a request');
    expect(field(el, 'name')!.getAttribute('value')).toBe('Purchases');
    expect(options(el, 'slot-manager')).toEqual(['Maya Chen (@maya)', 'Finance']);
    expect(options(el, 'slot-finance')).toEqual(['Finance']);
    expect(options(el, 'slot-news')).toEqual(['# purchases']);
    expect(options(el, 'slot-checks')).toEqual(['No job', 'price-check']);
    expect(crowdedRows(el)).toEqual([]);
  });

  it('asks for a repository only when a hook needs one, and asks no service in vain', async () => {
    const t = purchases();
    t.integration_hooks = [];
    t.slots = t.slots!.filter((s) => s.kind === 'role');
    const { el, calls } = await mount(t);
    expect(rows(el)).toEqual(['name', 'team', 'slot-manager', 'slot-finance']);
    expect(calls.some((c) => /combine|sharkfin|nexus/.test(c.url))).toBe(false);
  });

  it('says what is missing, marks it on Start and sends nothing', async () => {
    const { el, calls, started } = await mount();
    expect(el.querySelector('[data-missing]')!.textContent).toBe('Team is still missing.');
    expect(marked(el)).toEqual([]);
    act(el, 'start');
    await tick();
    expect(marked(el)).toEqual(['team', 'slot-manager', 'slot-finance', 'slot-buyer', 'slot-news', 'repository']);
    expect(['team', 'slot-manager', 'slot-finance', 'slot-buyer', 'slot-news', 'repository'].map((r) => hint(el, r))).toEqual([
      'Choose a team.',
      'Choose a person or group.',
      'Choose a group.',
      'Choose an agent.',
      'Choose a channel.',
      'Choose a repository.',
    ]);
    expect(field(el, 'slot-finance')!.getAttribute('placeholder')).toBe('Choose a group');
    chooseAll(el);
    input(field(el, 'name'), ' ');
    expect(marked(el)).toEqual(['name']);
    expect(el.querySelector('[data-missing]')!.textContent).toBe('Name is still missing.');
    act(el, 'start');
    await tick();
    expect(writes(calls)).toEqual([]);
    expect(started).toEqual([]);
  });

  it('goes to the first missing field on Start, with its list closed', async () => {
    const { el } = await mount();
    document.body.append(el);
    try {
      chooseAll(el);
      input(field(el, 'slot-finance'), '');
      input(field(el, 'repository'), '');
      // jsdom has no components: stand in for the field that the combobox renders, and the list that opens on focus.
      const combobox = field(el, 'slot-finance') as HTMLElement & { open?: boolean };
      const inner = combobox.appendChild(document.createElement('input'));
      inner.addEventListener('focus', () => { combobox.open = true; });
      const scrolled = vi.fn();
      el.querySelector('[data-row="slot-finance"]')!.scrollIntoView = scrolled;
      act(el, 'start');
      expect(document.activeElement).toBe(inner);
      expect(combobox.open).toBe(false);
      expect(scrolled).toHaveBeenCalledTimes(1);
      click(inner);
      expect(combobox.open).toBe(true);
    } finally {
      el.remove();
    }
  });

  it('saves the choices, then adds the board with its rules and repository', async () => {
    const { el, calls, started } = await mount();
    chooseAll(el);
    input(field(el, 'name'), 'Office purchases');
    expect(el.querySelector('[data-missing]')!.textContent).toBe('');
    act(el, 'start');
    await tick();
    const [patch, post, ...rest] = writes(calls);
    expect(rest).toEqual([]);
    expect(`${patch!.method} ${patch!.url}`).toBe('PATCH /v1/templates/tpl_p');
    expect(JSON.stringify(patch!.body)).not.toMatch(/slot:(?!checks)/);
    expect(`${post!.method} ${post!.url}`).toBe('POST /v1/instances');
    expect(post!.body).toMatchObject({
      template_id: 'tpl_p',
      team_id: 'team_1',
      name: 'Office purchases',
      integration_configs: [
        { adapter_type: 'combine', config: { repo: 'shop' } },
        { adapter_type: 'github', config: { repo: 'acme/shop', default_base: 'main' } },
      ],
      rules: [{ key: 'ask' }, { key: 'note' }],
    });
    expect(JSON.stringify(post!.body)).not.toContain('slot:');
    expect(started).toEqual(['ins_new']);
  });

  it('shows why it could not start, keeps the choices and can try again', async () => {
    const { el, started, override } = await mount(purchases(), { 'POST /v1/instances': { status: 403, body: { detail: 'instance:write is missing' } } });
    chooseAll(el);
    act(el, 'start');
    await tick();
    expect(el.querySelector('[data-error="start"] void-banner-title')!.textContent).toBe('Purchases could not be started. Try again.');
    expect(el.querySelector('[data-error="start"] void-banner-description')!.textContent).toBe('instance:write is missing');
    expect(field(el, 'team')!.getAttribute('value')).toBe('team_1');
    delete override['POST /v1/instances'];
    act(el, 'start');
    await tick();
    expect(started).toEqual(['ins_new']);
    expect(el.querySelector('[data-error="start"]')).toBeNull();
  });

  it('offers only a new board when the workflow has one', async () => {
    const { el } = await mount(purchases(), { 'GET /v1/instances': { body: [{ id: 'ins_1', template_id: 'tpl_p', name: 'Purchases' }] } });
    expect(el.querySelector('[data-action="start"]')!.textContent!.trim()).toBe('Try on a new board');
    expect(el.textContent).not.toContain('Update');
    expect(rows(el)).not.toContain('slot-checks');
  });

  it('works without the service of an optional choice, and not without that of a required one', async () => {
    const nexusDown = await mount(purchases(), { 'GET /forts/main/api/nexus/v1/job-format': { status: 502 } });
    expect(options(nexusDown.el, 'slot-checks')).toEqual(['No job']);
    dispose?.();
    resetPrincipalsCache();
    const { el, override } = await mount(purchases(), { 'GET /forts/main/api/hive/v1/roles': { status: 502 } });
    expect(el.querySelector('[data-error="options"]')).not.toBeNull();
    expect(el.querySelector('[data-action="start"]')).toBeNull();
    delete override['GET /forts/main/api/hive/v1/roles'];
    act(el, 'reload');
    await tick();
    expect(el.querySelector('[data-action="start"]')).not.toBeNull();
  });

  it('leaves for the boards with "Boards" and "Not now"', async () => {
    const { el, left, calls } = await mount();
    expect(el.querySelector('[data-action="back"]')!.getAttribute('href')).toBe('/forts/main/flow/boards');
    act(el, 'back');
    act(el, 'not-now');
    expect(left).toHaveBeenCalledTimes(2);
    expect(writes(calls)).toEqual([]);
  });
});
