// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../src/index';
import { BUSY_ATTR, createBusyTracker } from '../src/lib/busy';
import { check, click, input, instance, mockFetch, template, tick, workItem } from './helpers';

const project = { id: 'prj_1', name: 'Flow', description: '', channel_name: '#flow', vocabulary_id: 'v', retention_days: null };
const bot = { id: 'bot_1', project_id: 'prj_1', api_key_id: 'kid', hive_role_assignments: [] };

let el: HTMLElement;
const isBusy = () => el.getAttribute(BUSY_ATTR) === 'true';
const buttons = (text: string) => Array.from(el.querySelectorAll('void-button')).filter((b) => b.textContent?.trim() === text);
const dialog = (title: string) =>
  Array.from(el.querySelectorAll('void-dialog')).find((d) => d.querySelector('void-dialog-title')?.textContent?.startsWith(title))!;
const inDialog = (title: string, text: string) =>
  Array.from(dialog(title).querySelectorAll('void-button')).find((b) => b.textContent?.trim() === text);
const field = <T extends HTMLElement = HTMLInputElement>(sel: string) => el.querySelector(sel) as T;

function routes(opts: { bot?: boolean; patchStatus?: number } = {}) {
  let item = workItem({ fields: { meta: { a: 1 } } });
  return mockFetch((c) => {
    const path = c.url.split('?')[0];
    if (path === '/v1/projects') return { body: c.method === 'POST' ? project : [project] };
    if (path === '/v1/projects/prj_1') return { body: project };
    if (path === '/v1/projects/prj_1/bot' && c.method === 'GET') return opts.bot ? { body: bot } : undefined;
    if (path === '/v1/projects/prj_1/bot' || path === '/v1/projects/prj_1/bot/rotate-key') {
      return { body: { bot, plaintext_api_key: 'one-time-key' } };
    }
    if (path === '/v1/vocabularies') return { body: [] };
    if (path === '/v1/instances') return { body: [instance] };
    if (path === '/v1/instances/ins_1') return { body: instance };
    if (path === '/v1/instances/ins_1/items') return { status: c.method === 'POST' ? 201 : 200, body: c.method === 'POST' ? item : [item] };
    if (path === '/v1/templates/tpl_1') return { body: template };
    if (path === '/v1/items/wi_1/history' || path === '/v1/items/wi_1/links') return { body: [] };
    if (path === '/v1/items/wi_1') {
      if (c.method === 'PATCH') {
        if (opts.patchStatus) return { status: opts.patchStatus, body: { detail: 'nope' } };
        item = { ...item, ...(c.body as object), updated_at: '2026-01-03T00:00:00Z' };
      }
      return { body: item };
    }
    if (path === '/v1/items/wi_1/transition') {
      item = { ...item, current_step_id: 'stp_doing', updated_at: '2026-01-04T00:00:00Z' };
      return { body: item };
    }
    return undefined;
  });
}

async function open(route: string) {
  el = document.createElement('div');
  document.body.append(el);
  mount(el, { connected: true, route });
  await tick();
  expect(el.hasAttribute(BUSY_ATTR)).toBe(false);
}

afterEach(() => {
  unmount(el);
  el.remove();
  vi.unstubAllGlobals();
});

describe('busy tracker', () => {
  it('stays busy until every hold is released, and ignores double releases', () => {
    el = document.createElement('div');
    const t = createBusyTracker(el);
    const a = t.hold();
    const b = t.hold();
    a();
    a();
    expect(isBusy()).toBe(true);
    b();
    expect(el.hasAttribute(BUSY_ATTR)).toBe(false);
  });
});

describe('busy flag: work item detail', () => {
  it('is set by an edit and cleared by reverting, discarding or saving', async () => {
    routes();
    await open('/flow/work-items/wi_1');
    click(field('[data-action="edit"]'));
    const title = field('void-input[name="title"]');
    input(title, 'Renamed');
    expect(isBusy()).toBe(true);
    const removed = vi.spyOn(el, 'removeAttribute');
    input(title, 'Renamed again');
    expect(removed).not.toHaveBeenCalled();
    input(title, 'Fix bug');
    expect(isBusy()).toBe(false);

    input(title, 'Renamed');
    click(buttons('Discard changes')[0]);
    expect(isBusy()).toBe(false);

    click(field('[data-action="edit"]'));
    input(field('void-input[name="title"]'), 'Renamed');
    click(field('[data-action="save"]'));
    expect(isBusy()).toBe(true);
    await tick();
    expect(isBusy()).toBe(false);
  });

  it.each([409, 500])('stays set when the save fails with %i', async (patchStatus) => {
    routes({ patchStatus });
    await open('/flow/work-items/wi_1');
    click(field('[data-action="edit"]'));
    input(field('void-input[name="title"]'), 'Renamed');
    click(field('[data-action="save"]'));
    await tick();
    expect(isBusy()).toBe(true);
  });

  it('is set by field text that does not parse yet', async () => {
    routes();
    await open('/flow/work-items/wi_1');
    click(field('[data-action="edit"]'));
    input(field('[data-field="meta"] void-textarea'), '{"a":');
    expect(isBusy()).toBe(true);
    input(field('[data-field="meta"] void-textarea'), '{"a":1}');
    expect(isBusy()).toBe(false);
  });

  it('is set by a typed comment until the transition is done', async () => {
    routes();
    await open('/flow/work-items/wi_1');
    click(field('[data-action="add-note"]'));
    input(field('[data-action="comment"]'), 'because');
    expect(isBusy()).toBe(true);
    click(field('[data-transition="trn_start"]'));
    expect(isBusy()).toBe(true);
    await tick();
    expect(isBusy()).toBe(false);
  });

  it('is cleared when leaving the item', async () => {
    routes();
    await open('/flow/work-items/wi_1');
    click(field('[data-action="edit"]'));
    input(field('void-input[name="title"]'), 'Renamed');
    click(Array.from(el.querySelectorAll('void-breadcrumbs a')).find((a) => a.textContent?.trim() === 'All Issues'));
    expect(isBusy()).toBe(false);
  });
});

describe('busy flag: dialogs', () => {
  it('covers project create: cancel, dismiss and submit', async () => {
    routes();
    await open('/flow/projects');
    click(buttons('New Project')[0]);
    expect(isBusy()).toBe(true);
    click(inDialog('Create Project', 'Cancel'));
    expect(isBusy()).toBe(false);

    click(buttons('New Project')[0]);
    dialog('Create Project').dispatchEvent(new CustomEvent('void-close'));
    flush();
    expect(isBusy()).toBe(false);

    click(buttons('New Project')[0]);
    input(dialog('Create Project').querySelector('void-input') as never, 'P');
    click(inDialog('Create Project', 'Create'));
    expect(isBusy()).toBe(true);
    await tick();
    expect(isBusy()).toBe(false);
  });

  it('covers quick-create', async () => {
    routes();
    await open('/flow/work-items?view=board');
    click(field('[data-action="new-item"]'));
    expect(isBusy()).toBe(true);
    click(inDialog('New item', 'Cancel'));
    expect(isBusy()).toBe(false);

    click(field('[data-action="new-item"]'));
    input(field('void-input[name="title"]'), 'New');
    click(field('[data-action="create-item"]'));
    await tick();
    expect(isBusy()).toBe(false);
  });

  it('never drops between submitting bot create and dismissing the key', async () => {
    routes();
    await open('/flow/projects/prj_1');
    click(buttons('Create Bot')[0]);
    expect(isBusy()).toBe(true);

    const removed = vi.spyOn(el, 'removeAttribute');
    click(inDialog('Create Bot', 'Create Bot'));
    // Closing the dialog does not cancel the request; its key still arrives.
    click(inDialog('Create Bot', 'Cancel'));
    expect(isBusy()).toBe(true);
    await tick();
    expect(el.textContent).toContain('one-time-key');
    expect(isBusy()).toBe(true);
    expect(removed).not.toHaveBeenCalled();

    await dismissKey();
    expect(isBusy()).toBe(false);
  });

  it('covers key rotation from the request to the dismissal', async () => {
    routes({ bot: true });
    await open('/flow/projects/prj_1');
    click(buttons('Rotate Key')[0]);
    expect(isBusy()).toBe(true);
    await tick();
    expect(el.textContent).toContain('one-time-key');
    expect(isBusy()).toBe(true);
    await dismissKey();
    expect(isBusy()).toBe(false);
  });

  it('stays set until the last of several overlapping holders closes', async () => {
    routes({ bot: true });
    await open('/flow/projects/prj_1');
    click(buttons('Rotate Key')[0]);
    await tick();
    click(buttons('Edit')[0]);
    await dismissKey();
    expect(isBusy()).toBe(true);
    click(inDialog('Edit Project', 'Cancel'));
    expect(isBusy()).toBe(false);
  });
});

describe('busy flag: unmount', () => {
  it('is removed on unmount and not set again by late responses', async () => {
    routes({ bot: true });
    await open('/flow/projects/prj_1');
    click(buttons('Edit')[0]);
    click(buttons('Rotate Key')[0]);
    expect(isBusy()).toBe(true);
    unmount(el);
    expect(el.hasAttribute(BUSY_ATTR)).toBe(false);
    await tick();
    expect(el.hasAttribute(BUSY_ATTR)).toBe(false);
  });
});

async function dismissKey() {
  check(el.querySelector('void-card void-checkbox'));
  click(buttons('I have saved it')[0]);
  await tick();
}
