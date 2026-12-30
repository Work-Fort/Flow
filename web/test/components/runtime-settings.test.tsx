// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../../src/index';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const RUNTIME = '/v1/settings/runtime';

type Answer = { status?: number; body?: unknown };
type Settings = { auto_switch?: string; wake_controller?: boolean; advertise_notification_path?: boolean };

const failure = { status: 500, body: { detail: 'boom' } };
const forbidden = { status: 403, body: { code: 'permission_denied' } };

describe('Runtime settings', () => {
  let el: HTMLElement | undefined;
  let flow: { settings: Settings; revision: number; extra: Record<string, unknown> };

  /** Like Flow's own answer: false is left out, revisions are strings. */
  const answer = (): Answer => ({
    body: {
      settings: Object.fromEntries(Object.entries(flow.settings).filter(([, v]) => v !== false)),
      saved_revision: String(flow.revision),
      applied_revision: String(flow.revision),
      initialized: true,
      ...flow.extra,
    },
  });

  /** Opens the settings on a Flow that checks the revision; `special` may answer instead. */
  async function open(special?: (c: Call) => Answer | undefined, extra: Record<string, unknown> = {}, settings: Settings = {}) {
    flow = { settings: { auto_switch: 'AUTO_SWITCH_MODE_OFF', ...settings }, revision: 7, extra };
    const calls = mockFetch((c) => {
      if (c.url === '/v1/me/preferences') return { body: { preferences: {} } };
      if (c.url === '/v1/settings/nexus-origins') return { status: 403, body: { code: 'permission_denied' } };
      if (c.url !== RUNTIME) return { body: [] };
      const other = special?.(c);
      if (other) return other;
      if (c.method === 'PATCH') {
        const { expected_revision, ...change } = c.body as Settings & { expected_revision: string };
        if (expected_revision !== String(flow.revision)) return { status: 409, body: { code: 'stale_revision' } };
        Object.assign(flow.settings, change);
        flow.revision++;
      }
      return answer();
    });
    el = document.createElement('div');
    mount(el, { connected: true, route: '/flow/settings' });
    await settle();
    return calls;
  }

  const settle = async () => {
    await tick();
    flush();
  };
  const section = () => el!.querySelector('[data-section="runtime-settings"]');
  const row = (key: string) => section()!.querySelector(`[data-setting="${key}"]`)!;
  const select = (key: string) => row(key).querySelector('select')!;
  const status = (key: string) => row(key).querySelector('[role="status"]')!.textContent;
  const alert = (key: string) => row(key).querySelector('[role="alert"]')?.textContent;
  const retry = (within: Element) => Array.from(within.querySelectorAll('void-button')).find((b) => b.textContent === 'Try again');
  const patches = (calls: Call[]) => calls.filter((c) => c.method === 'PATCH').map((c) => c.body);
  const choose = async (key: string, value: string) => {
    input(select(key), value);
    await settle();
  };

  afterEach(() => {
    if (el) unmount(el);
    el = undefined;
    vi.unstubAllGlobals();
  });

  it('is hidden, without an error, from those who may not read the settings', async () => {
    await open(() => forbidden);
    expect(section()).toBeNull();
    expect(el!.querySelector('[role="alert"]')).toBeNull();
    expect(Array.from(el!.querySelectorAll('h2')).map((h) => h.textContent)).toEqual(['Action badge']);
  });

  it('shows the saved settings below the action badge, and who changed them', async () => {
    await open(undefined, { updated_at: '2026-12-30T10:00:00Z', updated_by: 'kaz' }, { auto_switch: 'AUTO_SWITCH_MODE_DRY_RUN', wake_controller: true });
    expect(Array.from(el!.querySelectorAll('h2')).map((h) => h.textContent)).toEqual(['Action badge', 'Runtime settings', 'Worker defaults and Nexus connections']);
    expect(Array.from(select('auto_switch').options).map((o) => [o.value, o.textContent])).toEqual([['off', 'Off'], ['dry-run', 'Dry run'], ['on', 'On']]);
    expect(['auto_switch', 'wake_controller', 'advertise_notification_path'].map((k) => select(k).value)).toEqual(['dry-run', 'on', 'off']);
    expect(section()!.querySelector('[data-last-changed]')!.textContent).toMatch(/^Last changed .*2026.* by kaz$/);
    expect(section()!.textContent).not.toContain('Saved');
  });

  it('says that quota-reset rules still run in dry run', async () => {
    await open();
    expect(row('auto_switch').querySelector('[data-void-type="caption"]')!.textContent).toBe(
      'Switch worker accounts automatically when quotas drop. Dry run only reports switches, though quota-reset rules still run.',
    );
  });

  it('leaves out who changed them when Flow does not say', async () => {
    await open();
    expect(section()!.querySelector('[data-last-changed]')).toBeNull();
  });

  it('shows a mode it does not know as unknown, never as off', async () => {
    await open(undefined, {}, { auto_switch: undefined });
    expect(select('auto_switch').selectedOptions[0]!.textContent).toBe('Unknown');
  });

  it('offers another try when loading fails', async () => {
    let fail = true;
    await open(() => (fail ? failure : undefined));
    expect(section()!.querySelector('[role="alert"]')!.textContent).toBe('Could not load runtime settings.');
    expect(section()!.querySelector('select')).toBeNull();
    fail = false;
    click(retry(section()!));
    await settle();
    expect(select('auto_switch').value).toBe('off');
    expect(section()!.textContent).not.toContain('Could not load');
  });

  it.each([
    ['auto_switch', 'dry-run', 'AUTO_SWITCH_MODE_DRY_RUN', {}],
    ['auto_switch', 'on', 'AUTO_SWITCH_MODE_ON', {}],
    ['auto_switch', 'off', 'AUTO_SWITCH_MODE_OFF', { auto_switch: 'AUTO_SWITCH_MODE_ON' }],
    ['wake_controller', 'on', true, {}],
    ['wake_controller', 'off', false, { wake_controller: true }],
    ['advertise_notification_path', 'on', true, {}],
    ['advertise_notification_path', 'off', false, { advertise_notification_path: true }],
  ])('sends only %s when it is set to %s', async (key, value, wire, before) => {
    const calls = await open(undefined, {}, before);
    await choose(key, value);
    expect(patches(calls)).toEqual([{ expected_revision: '7', [key]: wire }]);
    expect(select(key).value).toBe(value);
    expect(status(key)).toBe('Saved');
  });

  it('saves one change at a time, each on the revision of the one before', async () => {
    const calls = await open();
    input(select('auto_switch'), 'on');
    input(select('wake_controller'), 'on');
    input(select('auto_switch'), 'dry-run');
    expect(patches(calls)).toHaveLength(1);
    await settle();
    expect(patches(calls)).toEqual([
      { expected_revision: '7', auto_switch: 'AUTO_SWITCH_MODE_ON' },
      { expected_revision: '8', wake_controller: true },
      { expected_revision: '9', auto_switch: 'AUTO_SWITCH_MODE_DRY_RUN' },
    ]);
    expect([select('auto_switch').value, select('wake_controller').value]).toEqual(['dry-run', 'on']);
  });

  it('goes back to the saved value for those who may only read', async () => {
    await open((c) => (c.method === 'PATCH' ? forbidden : undefined));
    await choose('wake_controller', 'on');
    expect(select('wake_controller').value).toBe('off');
    expect(alert('wake_controller')).toBe('You have view-only access to runtime settings.');
    expect(retry(section()!)).toBeUndefined();
    expect(status('wake_controller')).toBe('');
  });

  it('offers another try when saving fails', async () => {
    let fail = true;
    await open((c) => (fail && c.method === 'PATCH' ? failure : undefined));
    await choose('auto_switch', 'on');
    expect(select('auto_switch').value).toBe('off');
    expect(alert('auto_switch')).toBe('Could not save this setting.');
    expect(alert('wake_controller')).toBeUndefined();
    fail = false;
    click(retry(row('auto_switch')));
    await settle();
    expect(select('auto_switch').value).toBe('on');
    expect(status('auto_switch')).toBe('Saved');
    expect(alert('auto_switch')).toBeUndefined();
  });

  it("shows someone else's change after a conflict, and saves on top of it on another try", async () => {
    const calls = await open();
    flow.settings.wake_controller = true;
    flow.revision = 12;
    await choose('auto_switch', 'on');
    expect(alert('auto_switch')).toBe('Could not save this setting.');
    expect([select('auto_switch').value, select('wake_controller').value]).toEqual(['off', 'on']);
    click(retry(row('auto_switch')));
    await settle();
    expect(patches(calls).at(-1)).toEqual({ expected_revision: '12', auto_switch: 'AUTO_SWITCH_MODE_ON' });
    expect(status('auto_switch')).toBe('Saved');
  });

  it('says in the row of a setting why it is not active', async () => {
    await open(undefined, { applied_revision: '6', apply_error: 'auto_switch: no usage source (Allot) is configured; wake_controller: a; b' });
    expect(status('auto_switch')).toBe('Saved, not active: no usage source (Allot) is configured');
    expect(status('wake_controller')).toBe('Saved, not active: a; b');
    expect(status('advertise_notification_path')).toBe('');
  });

  it('replaces "Saved" with why the change is not active', async () => {
    await open();
    flow.extra = { applied_revision: '7', apply_error: 'wake_controller: the waiting wakes can\'t be read' };
    await choose('wake_controller', 'on');
    expect(status('wake_controller')).toBe("Saved, not active: the waiting wakes can't be read");
  });

  it.each([
    [{ applied_revision: '6' }, 'Saved, waiting to take effect.'],
    [{ applied_revision: '6', apply_error: 'revision 7 is being applied' }, 'Saved, waiting to take effect.'],
    [{ applied_revision: '6', apply_error: "the saved settings can't be read" }, "Saved, not active: the saved settings can't be read"],
  ])('shows a notice for all settings when Flow names none: %j', async (extra, notice) => {
    await open(undefined, extra);
    expect(section()!.querySelector('[data-notice="all"]')!.textContent).toBe(notice);
    expect(status('auto_switch')).toBe('');
  });
});
