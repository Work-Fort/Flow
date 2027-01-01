// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../../src/index';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const RUNTIME = '/v1/settings/runtime';

type Answer = { status?: number; body?: unknown };
type Settings = { auto_switch?: string; wake_controller?: boolean; advertise_notification_path?: boolean; worker_timeout_seconds?: number };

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
    expect(Array.from(el!.querySelectorAll('h2')).map((h) => h.textContent)).toEqual(['Action badge', 'Runtime settings', 'Worker defaults and Compute connections']);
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

  describe('worker run limit', () => {
    const LIMIT = 'worker_timeout_seconds';
    const limit = () => select(LIMIT);
    /** The dropdown next to the texts; the one for the unit is inside them. */
    const main = () => row(LIMIT).querySelector<HTMLSelectElement>('select[aria-label="Worker run limit"]')!;
    const shown = () => main().selectedOptions[0]!.textContent;
    const options = () => Array.from(main().options).map((o) => o.textContent);
    const custom = () => row(LIMIT).querySelector('[data-custom-limit]');
    const unit = () => custom()!.querySelector('select')!;
    const saveButton = () => custom()!.querySelector('void-button')!;
    const openWith = (seconds: number | undefined, special?: (c: Call) => Answer | undefined) =>
      open(special, {}, { worker_timeout_seconds: seconds });
    const pick = async (value: string) => {
      input(main(), value);
      await settle();
    };
    const PRESETS = ['1 hour', '2 hours', '4 hours', '8 hours', 'Unlimited', 'Custom'];

    it('is the first setting, and says what happens at the limit and to whom a change applies', async () => {
      await openWith(7200);
      expect(section()!.querySelector('[data-setting]')).toBe(row(LIMIT));
      expect(limit()).toBe(main());
      expect(shown()).toBe('2 hours');
      expect(options()).toEqual(PRESETS);
      expect(custom()).toBeNull();
      expect(row(LIMIT).querySelector('[data-void-type="caption"]')!.textContent).toBe(
        'Workers that reach this limit wrap up and are stopped. Changes apply only to newly started workers.',
      );
    });

    it.each([['3600', '1 hour'], ['14400', '4 hours'], ['28800', '8 hours'], ['0', 'Unlimited']])('saves %s seconds as %s at once', async (value, text) => {
      const calls = await openWith(7200);
      await pick(value);
      expect(patches(calls)).toEqual([{ expected_revision: '7', [LIMIT]: Number(value) }]);
      expect(shown()).toBe(text);
      expect(status(LIMIT)).toBe('Saved');
    });

    it('treats unlimited as a choice like the others: no 0, no warning, no dialog', async () => {
      await openWith(0);
      expect(shown()).toBe('Unlimited');
      expect(options()).toEqual(PRESETS);
      expect(row(LIMIT).textContent).not.toMatch(/\b0\b/);
      expect(alert(LIMIT)).toBeUndefined();
      expect(el!.querySelector('void-dialog[open], dialog[open], [tone="danger"], [tone="warning"]')).toBeNull();
    });

    it.each([[5400, '1 hour 30 minutes'], [10800, '3 hours'], [172800, '48 hours'], [60, '1 minute'], [3661, '1 hour 1 minute 1 second']])(
      'shows %d seconds as %s, never as unknown or the nearest choice',
      async (seconds, text) => {
        await openWith(seconds);
        expect(shown()).toBe(text);
        expect(options()).toEqual([...PRESETS.slice(0, 5), text, 'Custom']);
      },
    );

    it('saves a custom limit only on Save, and then shows the limit itself', async () => {
      const calls = await openWith(7200);
      await pick('custom');
      expect(shown()).toBe('Custom');
      expect(custom()!.querySelector('void-input')!.getAttribute('value')).toBe('2');
      expect(Array.from(unit().options).map((o) => o.textContent)).toEqual(['minutes', 'hours']);
      input(custom()!.querySelector('void-input'), '3');
      await settle();
      expect(patches(calls)).toEqual([]);
      click(saveButton());
      await settle();
      expect(patches(calls)).toEqual([{ expected_revision: '7', [LIMIT]: 10800 }]);
      expect(shown()).toBe('3 hours');
      expect(custom()).toBeNull();
      expect(status(LIMIT)).toBe('Saved');
    });

    it('has the custom line in the same size as the dropdown', async () => {
      await openWith(7200);
      await pick('custom');
      expect(custom()!.querySelectorAll('void-input, void-select, void-button')).toHaveLength(3);
      expect(custom()!.querySelector('[size]')).toBeNull();
    });

    it('takes minutes too', async () => {
      const calls = await openWith(0);
      await pick('custom');
      input(custom()!.querySelector('void-input'), '90');
      input(unit(), 'minutes');
      click(saveButton());
      await settle();
      expect(patches(calls)).toEqual([{ expected_revision: '7', [LIMIT]: 5400 }]);
      expect(shown()).toBe('1 hour 30 minutes');
    });

    it.each(['', '0', '-1', 'x', '99999999999'])('does not save %j as a custom limit', async (amount) => {
      const calls = await openWith(7200);
      await pick('custom');
      input(custom()!.querySelector('void-input'), amount);
      expect(saveButton().hasAttribute('disabled')).toBe(true);
      click(saveButton());
      await settle();
      expect(patches(calls)).toEqual([]);
    });

    it('closes the custom line without saving when the saved limit is chosen again', async () => {
      const calls = await openWith(7200);
      await pick('custom');
      await pick('7200');
      expect(custom()).toBeNull();
      expect(shown()).toBe('2 hours');
      expect(patches(calls)).toEqual([]);
    });

    it('keeps what was typed when saving it fails', async () => {
      let fail = true;
      await openWith(7200, (c) => (fail && c.method === 'PATCH' ? failure : undefined));
      await pick('custom');
      input(custom()!.querySelector('void-input'), '3');
      click(saveButton());
      await settle();
      expect(alert(LIMIT)).toBe('Could not save this setting.');
      expect(custom()!.querySelector('void-input')!.getAttribute('value')).toBe('3');
      fail = false;
      click(saveButton());
      await settle();
      expect(shown()).toBe('3 hours');
      expect(alert(LIMIT)).toBeUndefined();
    });

    it.each(['0', 'custom'])('goes back to the saved limit for those who may only read (%s)', async (value) => {
      await openWith(7200, (c) => (c.method === 'PATCH' ? forbidden : undefined));
      await pick(value);
      if (value === 'custom') {
        click(saveButton());
        await settle();
      }
      expect(shown()).toBe('2 hours');
      expect(custom()).toBeNull();
      expect(alert(LIMIT)).toBe('You have view-only access to runtime settings.');
      expect(retry(row(LIMIT))).toBeUndefined();
    });

    it('does not pass off a Flow that is older than the setting as unlimited', async () => {
      await openWith(undefined);
      expect(shown()).toBe('Not available');
    });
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
