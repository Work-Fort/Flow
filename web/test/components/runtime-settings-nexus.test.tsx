// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../../src/index';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const RUNTIME = '/v1/settings/runtime';

type Answer = { status?: number; body?: unknown };
type Settings = Record<string, unknown>;

const SAVED: Settings = {
  nexus_vm_image: 'registry.example.com/worker:1',
  nexus_network: 'workers',
  nexus_worker_shares: ['cache', 'tools/bin'],
  nexus_urls: ['https://a.example.com', 'https://b.example.com'],
  default_nexus_jobs_url: 'https://jobs.example.com',
  scoped_nexus_jobs_urls: [
    { url: 'https://one.example.com', scopes: ['prj_1', 'ins_2'] },
    { url: 'https://two.example.com', scopes: ['prj_3'] },
  ],
  nexus_webhook_subscriptions: [{ subscription_id: 'wh_1' }, { subscription_id: 'wh_2' }],
};

const problem = (status: number, code: string): Answer => ({ status, body: { status, code, detail: `raw detail of ${code}` } });

describe('Worker defaults and Compute connections', () => {
  let el: HTMLElement | undefined;
  let flow: { settings: Settings; revision: number; extra: Settings };

  /** Opens the settings on a Flow that checks the revision; `special` may answer instead. */
  async function open(settings: Settings = {}, special?: (c: Call) => Answer | undefined, extra: Settings = {}) {
    flow = { settings: { auto_switch: 'AUTO_SWITCH_MODE_OFF', ...settings }, revision: 7, extra };
    const calls = mockFetch((c) => {
      if (c.url === '/v1/me/preferences') return { body: { preferences: {} } };
      if (c.url === '/v1/settings/nexus-origins') return { status: 403, body: { code: 'permission_denied' } };
      if (c.url !== RUNTIME) return { body: [] };
      const other = special?.(c);
      if (other) return other;
      if (c.method === 'PATCH') {
        const { expected_revision, ...change } = c.body as Settings;
        if (expected_revision !== String(flow.revision)) return problem(409, 'stale_revision');
        for (const [key, value] of Object.entries(change)) {
          // A list comes in a message of its own; {} clears it.
          flow.settings[key] = typeof value === 'object' ? (Object.values(value as object)[0] ?? []) : value;
        }
        flow.revision++;
      }
      const revision = String(flow.revision);
      return { body: { settings: flow.settings, saved_revision: revision, applied_revision: revision, initialized: true, ...flow.extra } };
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
  const section = () => el!.querySelector('[data-section="worker-defaults"]');
  const row = (key: string) => section()!.querySelector(`[data-setting="${key}"]`)!;
  const control = (key: string) => row(key).querySelector('void-input, void-textarea')!;
  // The attribute: without the registered element, only `input` sets the property.
  const value = (e: Element) => e.getAttribute('value') ?? '';
  const servers = () => Array.from(row('scoped_nexus_jobs_urls').querySelectorAll('[data-server]'));
  const part = (server: Element, label: string) => server.querySelector(`[aria-label="${label}"]`)!;
  const serverValues = () => servers().map((s) => [value(part(s, 'Server URL')), value(part(s, 'Project or workflow IDs'))]);
  const button = (within: Element, text: string) => Array.from(within.querySelectorAll('void-button')).find((b) => b.textContent?.trim() === text);
  const isDisabled = (b: Element | undefined) => (b as HTMLButtonElement).disabled === true || b!.hasAttribute('disabled');
  const status = (key: string) => row(key).querySelector('[role="status"]')!.textContent;
  const alert = (key: string) => row(key).querySelector('[role="alert"]')?.textContent;
  const patches = (calls: Call[]) => calls.filter((c) => c.method === 'PATCH').map((c) => c.body);
  const press = async (key: string, text: string) => {
    click(button(row(key), text));
    await settle();
  };
  const enter = async (key: string, text: string) => {
    input(control(key), text);
    await press(key, 'Save');
  };

  afterEach(() => {
    if (el) unmount(el);
    el = undefined;
    vi.unstubAllGlobals();
  });

  it('is hidden with one request from those who may not read the settings', async () => {
    const calls = await open({}, () => problem(403, 'permission_denied'));
    expect(section()).toBeNull();
    expect(el!.querySelector('[role="alert"]')).toBeNull();
    expect(calls.filter((c) => c.url === RUNTIME)).toHaveLength(1);
  });

  it('shows the saved values of all seven settings', async () => {
    const calls = await open(SAVED);
    expect(section()!.querySelector('h2')!.textContent).toBe('Worker defaults and Compute connections');
    expect(Array.from(section()!.querySelectorAll('[data-setting]')).map((r) => r.getAttribute('data-setting'))).toEqual(Object.keys(SAVED));
    expect(value(control('nexus_vm_image'))).toBe('registry.example.com/worker:1');
    expect(value(control('nexus_network'))).toBe('workers');
    expect(value(control('nexus_worker_shares'))).toBe('cache\ntools/bin');
    expect(value(control('nexus_urls'))).toBe('https://a.example.com\nhttps://b.example.com');
    expect(value(control('default_nexus_jobs_url'))).toBe('https://jobs.example.com');
    expect(serverValues()).toEqual([['https://one.example.com', 'prj_1, ins_2'], ['https://two.example.com', 'prj_3']]);
    expect(value(control('nexus_webhook_subscriptions'))).toBe('wh_1\nwh_2');
    expect(calls.filter((c) => c.url === RUNTIME)).toHaveLength(1);
  });

  it.each([
    ['nexus_vm_image', 'Worker VM image', 'Default container or VM image for new Workflows workers.', 'Leave blank to clear'],
    ['nexus_network', 'Worker network', 'Default Compute network name for worker VMs.', 'Leave blank to clear'],
    ['nexus_worker_shares', 'Worker shares', 'Default Compute share names mounted into worker VMs, one per line.', 'One share name per line'],
    ['nexus_urls', 'Worker Compute servers', 'Compute server URLs where Workflows can start worker VMs, one per line.', 'https://compute.example.com'],
    ['default_nexus_jobs_url', 'Default Compute jobs server', 'Compute server URL that runs jobs for any project.', 'https://compute.example.com'],
    ['nexus_webhook_subscriptions', 'Compute webhook subscriptions', 'Webhook subscription IDs (wh_...) accepted from Compute, one per line.', 'wh_...'],
  ])('describes %s', async (key, label, caption, placeholder) => {
    await open();
    expect(Array.from(row(key).querySelectorAll('void-row-text > span')).map((s) => s.textContent)).toEqual([label, caption, '']);
    expect(control(key).getAttribute('aria-label')).toBe(label);
    expect(control(key).getAttribute('placeholder')).toBe(placeholder);
    expect(value(control(key))).toBe('');
  });

  it.each([
    ['nexus_vm_image', ' worker:2 ', 'worker:2'],
    ['nexus_network', 'lab', 'lab'],
    ['nexus_worker_shares', 'one\n\n two \n', { shares: ['one', 'two'] }],
    ['nexus_urls', 'https://c.example.com\n', { urls: ['https://c.example.com'] }],
    ['default_nexus_jobs_url', 'https://d.example.com', 'https://d.example.com'],
    ['nexus_webhook_subscriptions', 'wh_3\nwh_4', { subscriptions: [{ subscription_id: 'wh_3' }, { subscription_id: 'wh_4' }] }],
  ])('sends only %s when it is saved', async (key, text, wire) => {
    const calls = await open(SAVED);
    await enter(key, text);
    expect(patches(calls)).toEqual([{ expected_revision: '7', [key]: wire }]);
    expect(status(key)).toBe('Saved');
    expect(isDisabled(button(row(key), 'Save'))).toBe(true);
  });

  // ProtoJSON leaves out an empty list, so its message is {}: present, which clears the list.
  it.each([
    ['nexus_vm_image', ''],
    ['nexus_network', ''],
    ['nexus_worker_shares', {}],
    ['nexus_urls', {}],
    ['default_nexus_jobs_url', ''],
    ['nexus_webhook_subscriptions', {}],
  ])('clears %s when it is saved blank', async (key, wire) => {
    const calls = await open(SAVED);
    await enter(key, '');
    expect(patches(calls)).toEqual([{ expected_revision: '7', [key]: wire }]);
    expect(value(control(key))).toBe('');
    expect(status(key)).toBe('Saved');
  });

  it('saves nothing until something changes, and goes back on Reset', async () => {
    const calls = await open(SAVED);
    expect([isDisabled(button(row('nexus_network'), 'Save')), isDisabled(button(row('nexus_network'), 'Reset'))]).toEqual([true, true]);
    input(control('nexus_network'), 'lab');
    expect([isDisabled(button(row('nexus_network'), 'Save')), isDisabled(button(row('nexus_network'), 'Reset'))]).toEqual([false, false]);
    await press('nexus_network', 'Reset');
    expect(value(control('nexus_network'))).toBe('workers');
    expect(patches(calls)).toEqual([]);
  });

  it('saves one setting at a time, each on the revision of the one before', async () => {
    const calls = await open();
    input(control('nexus_network'), 'lab');
    input(control('nexus_vm_image'), 'worker:2');
    click(button(row('nexus_network'), 'Save'));
    click(button(row('nexus_vm_image'), 'Save'));
    expect(patches(calls)).toHaveLength(1);
    await settle();
    expect(patches(calls)).toEqual([
      { expected_revision: '7', nexus_network: 'lab' },
      { expected_revision: '8', nexus_vm_image: 'worker:2' },
    ]);
  });

  it('keeps what is typed while an earlier value is being saved', async () => {
    await open();
    input(control('nexus_network'), 'lab');
    click(button(row('nexus_network'), 'Save'));
    input(control('nexus_network'), 'lab-2');
    await settle();
    expect(flow.settings.nexus_network).toBe('lab');
    expect(value(control('nexus_network'))).toBe('lab-2');
    expect(isDisabled(button(row('nexus_network'), 'Save'))).toBe(false);
  });

  it('holds off a reload of the page while a change is not saved', async () => {
    await open();
    expect(el!.hasAttribute('data-wf-busy')).toBe(false);
    input(control('nexus_network'), 'lab');
    expect(el!.getAttribute('data-wf-busy')).toBe('true');
    await press('nexus_network', 'Save');
    expect(el!.hasAttribute('data-wf-busy')).toBe(false);
  });

  describe('scoped jobs servers', () => {
    const KEY = 'scoped_nexus_jobs_urls';

    it('adds the first one', async () => {
      const calls = await open();
      expect(row(KEY).textContent).toContain('Scoped Compute jobs servers');
      expect(row(KEY).textContent).toContain('Compute job servers restricted to specific projects or workflows.');
      expect(row(KEY).textContent).toContain('No scoped job servers configured.');
      await press(KEY, 'Add server');
      expect(row(KEY).textContent).not.toContain('No scoped job servers configured.');
      input(part(servers()[0]!, 'Server URL'), ' https://new.example.com ');
      input(part(servers()[0]!, 'Project or workflow IDs'), 'prj_1,ins_2  prj_3, ');
      await press(KEY, 'Save');
      expect(patches(calls)).toEqual([
        { expected_revision: '7', [KEY]: { destinations: [{ url: 'https://new.example.com', scopes: ['prj_1', 'ins_2', 'prj_3'] }] } },
      ]);
      expect(status(KEY)).toBe('Saved');
      expect(serverValues()).toEqual([['https://new.example.com', 'prj_1, ins_2, prj_3']]);
    });

    it('edits one in place and leaves out rows that stay blank', async () => {
      const calls = await open(SAVED);
      const scopes = part(servers()[1]!, 'Project or workflow IDs');
      input(scopes, 'prj_3, prj_4');
      expect(part(servers()[1]!, 'Project or workflow IDs')).toBe(scopes);
      await press(KEY, 'Add server');
      await press(KEY, 'Save');
      expect(patches(calls)).toEqual([
        {
          expected_revision: '7',
          [KEY]: {
            destinations: [
              { url: 'https://one.example.com', scopes: ['prj_1', 'ins_2'] },
              { url: 'https://two.example.com', scopes: ['prj_3', 'prj_4'] },
            ],
          },
        },
      ]);
      expect(servers()).toHaveLength(2);
    });

    it('removes one, then all', async () => {
      const calls = await open(SAVED);
      click(button(servers()[0]!, 'Remove'));
      expect(serverValues()).toEqual([['https://two.example.com', 'prj_3']]);
      await press(KEY, 'Save');
      click(button(servers()[0]!, 'Remove'));
      await press(KEY, 'Save');
      expect(patches(calls)).toEqual([
        { expected_revision: '7', [KEY]: { destinations: [{ url: 'https://two.example.com', scopes: ['prj_3'] }] } },
        { expected_revision: '8', [KEY]: {} },
      ]);
      expect(row(KEY).textContent).toContain('No scoped job servers configured.');
    });
  });

  it('goes back to the saved value for those who may only read', async () => {
    await open(SAVED, (c) => (c.method === 'PATCH' ? problem(403, 'permission_denied') : undefined));
    await enter('nexus_network', 'lab');
    expect(value(control('nexus_network'))).toBe('workers');
    expect(alert('nexus_network')).toBe('You have view-only access to runtime settings.');
    expect(status('nexus_network')).toBe('');
  });

  it('loads the latest settings after a conflict, and saves on top of them on another try', async () => {
    const calls = await open(SAVED);
    flow.settings.nexus_vm_image = 'theirs:1';
    flow.revision = 12;
    await enter('nexus_network', 'lab');
    expect(alert('nexus_network')).toBe('Settings changed elsewhere. Reloaded the latest values.');
    expect(value(control('nexus_vm_image'))).toBe('theirs:1');
    expect(value(control('nexus_network'))).toBe('lab');
    await press('nexus_network', 'Try again');
    expect(patches(calls).at(-1)).toEqual({ expected_revision: '12', nexus_network: 'lab' });
    expect(status('nexus_network')).toBe('Saved');
    expect(alert('nexus_network')).toBeUndefined();
  });

  it('does not say that it loaded the latest settings when it could not', async () => {
    let conflict = false;
    await open(SAVED, (c) => {
      if (c.method === 'PATCH') conflict = true;
      return conflict ? (c.method === 'PATCH' ? problem(409, 'stale_revision') : { status: 500 }) : undefined;
    });
    await enter('nexus_network', 'lab');
    expect(alert('nexus_network')).toBe('Could not save this setting.');
    expect(value(control('nexus_network'))).toBe('lab');
  });

  it.each([
    ['untrusted_origin', 'nexus_urls', 'https://new.example.com', 'This Compute server must be approved under Trusted Compute servers first.'],
    ['in_use', 'nexus_webhook_subscriptions', 'wh_1', 'Cannot remove a server or subscription that is still used by active work or workflows.'],
    ['invalid_request', 'nexus_vm_image', 'https://not an image', 'Check the format of this value and try again.'],
  ])('keeps the draft when Flow refuses it: %s', async (code, key, text, notice) => {
    let refuse = true;
    const calls = await open(SAVED, (c) => (refuse && c.method === 'PATCH' ? problem(422, code) : undefined));
    await enter(key, text);
    expect(alert(key)).toBe(notice);
    expect(value(control(key))).toBe(text);
    expect(section()!.textContent).not.toContain('raw detail');
    refuse = false;
    await press(key, 'Save');
    expect(patches(calls)).toHaveLength(2);
    expect(alert(key)).toBeUndefined();
    expect(status(key)).toBe('Saved');
  });

  it('removes the notice when the value is edited', async () => {
    await open(SAVED, (c) => (c.method === 'PATCH' ? problem(422, 'invalid_request') : undefined));
    await enter('nexus_vm_image', 'x//y');
    input(control('nexus_vm_image'), 'x/y');
    expect(alert('nexus_vm_image')).toBeUndefined();
  });

  it.each([
    [problem(503, 'unavailable'), 'Workflows is busy starting work. Try again shortly.'],
    [{ status: 503, body: 'not a problem document' }, 'Workflows is busy starting work. Try again shortly.'],
    [problem(500, 'internal'), 'Could not save this setting.'],
    [{ status: 422, body: null }, 'Could not save this setting.'],
  ])('offers another try, with the draft kept: %j', async (answer, notice) => {
    let fail = true;
    await open(SAVED, (c) => (fail && c.method === 'PATCH' ? answer : undefined));
    await enter('nexus_network', 'lab');
    expect(alert('nexus_network')).toBe(notice);
    expect(value(control('nexus_network'))).toBe('lab');
    fail = false;
    await press('nexus_network', 'Try again');
    expect(status('nexus_network')).toBe('Saved');
  });

  it.each(Object.keys(SAVED))('says in the row of %s why it is not active', async (key) => {
    await open(SAVED, undefined, { applied_revision: '6', apply_error: `auto_switch: no source; ${key}: a reason` });
    expect(status(key)).toBe('Saved, not active: a reason');
    expect(el!.querySelector('[data-setting="auto_switch"] [role="status"]')!.textContent).toBe('Saved, not active: no source');
    expect(el!.querySelector('[data-notice="all"]')).toBeNull();
  });

  it("reads Flow's own reasons: several for one setting, and one without a colon", async () => {
    await open(SAVED, undefined, {
      applied_revision: '6',
      apply_error:
        'nexus_webhook_subscriptions: there is no secret for wh_1; nexus_webhook_subscriptions: there is no secret for wh_2; ' +
        'nexus_urls has a server that is not approved for the credentials in use',
    });
    expect(status('nexus_webhook_subscriptions')).toBe('Saved, not active: there is no secret for wh_1; there is no secret for wh_2');
    expect(status('nexus_urls')).toBe('Saved, not active: has a server that is not approved for the credentials in use');
  });

  it('says that a saved value waits to take effect', async () => {
    await open();
    flow.extra = { applied_revision: '7', apply_error: 'revision 8 is being applied' };
    await enter('nexus_network', 'lab');
    expect(status('nexus_network')).toBe('Saved, waiting to take effect.');
    expect(status('nexus_vm_image')).toBe('');
  });
});
