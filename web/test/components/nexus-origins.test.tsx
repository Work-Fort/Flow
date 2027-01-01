// SPDX-License-Identifier: Apache-2.0
import { createRoot, flush } from 'solid-js';
import { NexusCredential, NexusPurpose } from '@workfort/proto';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../../src/index';
import { formatDateTime } from '../../src/lib/datetime';
import { createNexusOriginsStore } from '../../src/stores/nexus-origins';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const ORIGINS = '/v1/settings/nexus-origins';

type Answer = { status?: number; body?: unknown };
type Origin = { url: string; purpose: string; credential: string };

const failure: Answer = { status: 500, body: { detail: 'boom' } };
const problem = (status: number, code: string): Answer => ({ status, body: { status, code, detail: `raw detail of ${code}` } });

const A: Origin = { url: 'https://a.example.com', purpose: 'NEXUS_PURPOSE_WORKERS', credential: 'NEXUS_CREDENTIAL_WORKER_KEY' };
const B: Origin = { url: 'https://b.example.com', purpose: 'NEXUS_PURPOSE_WEBHOOK_REPLAY', credential: 'NEXUS_CREDENTIAL_CLIENT_CERTIFICATE' };
const C: Origin = { url: 'http://c.example.com:8080', purpose: 'NEXUS_PURPOSE_JOBS', credential: 'NEXUS_CREDENTIAL_SERVICE_TOKEN' };

let flow: { origins: Origin[]; revision: number; extra: Record<string, unknown> };

/** A Flow that checks the revision; `special` may answer instead. */
function serve(origins: Origin[], special?: (c: Call) => Answer | undefined, extra: Record<string, unknown> = {}) {
  flow = { origins, revision: 7, extra };
  const same = (a: Origin, b: Origin) => a.url === b.url && a.purpose === b.purpose && a.credential === b.credential;
  return mockFetch((c) => {
    if (c.url === '/v1/me/preferences') return { body: { preferences: {} } };
    if (c.url === '/v1/settings/runtime') return problem(403, 'permission_denied');
    if (c.url !== ORIGINS) return { body: [] };
    const other = special?.(c);
    if (other) return other;
    if (c.method === 'PATCH') {
      const { expected_revision, add = [], remove = [] } = c.body as { expected_revision: string; add?: Origin[]; remove?: Origin[] };
      if (expected_revision !== String(flow.revision)) return problem(409, 'stale_revision');
      flow.origins = [...flow.origins.filter((o) => !remove.some((r) => same(o, r))), ...add];
      flow.revision++;
    }
    return { body: { origins: flow.origins, revision: String(flow.revision), ...flow.extra } };
  });
}

const settle = async () => {
  await tick();
  flush();
};
const patches = (calls: Call[]) => calls.filter((c) => c.method === 'PATCH').map((c) => c.body);
const gets = (calls: Call[]) => calls.filter((c) => c.url === ORIGINS && c.method === 'GET').length;

afterEach(() => vi.unstubAllGlobals());

describe('Trusted Compute servers', () => {
  let el: HTMLElement | undefined;

  async function open(...args: Parameters<typeof serve>) {
    const calls = serve(...args);
    el = document.createElement('div');
    mount(el, { connected: true, route: '/flow/settings' });
    await settle();
    return calls;
  }

  const section = () => el!.querySelector('[data-section="nexus-origins"]');
  const control = (label: string) => section()!.querySelector(`[aria-label="${label}"]`)!;
  const options = (label: string) => Array.from((control(label) as HTMLSelectElement).options).map((o) => o.textContent);
  const button = (text: string, within: Element = section()!) =>
    Array.from(within.querySelectorAll('void-button')).find((b) => b.textContent?.trim() === text);
  const isDisabled = (b: Element | undefined) => (b as HTMLButtonElement).disabled === true || b!.hasAttribute('disabled');
  const rows = () => Array.from(section()!.querySelectorAll('[data-origin]'));
  const rowTexts = () => rows().map((r) => Array.from(r.querySelectorAll('span')).map((s) => s.textContent));
  const status = () => section()!.querySelector('[role="status"]')!.textContent;
  const alert = () => section()!.querySelector('[role="alert"]')?.textContent;
  const press = async (b: Element | undefined) => {
    click(b);
    await settle();
  };
  const fill = (o: { url: string; purpose: NexusPurpose; credential: NexusCredential }) => {
    input(control('Compute server URL'), o.url);
    input(control('Purpose'), String(o.purpose));
    input(control('Credential'), String(o.credential));
  };
  const D = { url: ' https://d.example.com ', purpose: NexusPurpose.JOBS, credential: NexusCredential.JOBS_KEY };
  const D_WIRE = { url: 'https://d.example.com', purpose: 'NEXUS_PURPOSE_JOBS', credential: 'NEXUS_CREDENTIAL_JOBS_KEY' };

  afterEach(() => {
    if (el) unmount(el);
    el = undefined;
  });

  it('is hidden, without an error, from those who may not see the approvals', async () => {
    const calls = await open([A], () => problem(403, 'permission_denied'));
    expect(section()).toBeNull();
    expect(el!.querySelector('[role="alert"]')).toBeNull();
    expect(gets(calls)).toBe(1);
  });

  it('is hidden while the approvals load', async () => {
    serve([A]);
    el = document.createElement('div');
    mount(el, { connected: true, route: '/flow/settings' });
    flush();
    expect(section()).toBeNull();
    await settle();
    expect(section()).not.toBeNull();
  });

  it('offers another try when loading fails', async () => {
    let fail = true;
    await open([A], () => (fail ? failure : undefined));
    expect(alert()).toBe('Could not load trusted Compute servers.');
    expect(button('Approve')).toBeUndefined();
    fail = false;
    await press(button('Try again'));
    expect(alert()).toBeUndefined();
    expect(rows()).toHaveLength(1);
  });

  it('shows the empty state and the form', async () => {
    await open([]);
    expect(section()!.querySelector('h2')!.textContent).toBe('Trusted Compute servers');
    expect(section()!.textContent).toContain('Approve which Compute servers may receive Workflows credentials.');
    expect(section()!.textContent).toContain('No trusted Compute servers approved yet.');
    expect(section()!.textContent).not.toContain('Blocked Compute servers');
    expect(section()!.querySelector('[data-last-changed]')).toBeNull();
    expect(control('Compute server URL').getAttribute('placeholder')).toBe('https://compute.example.com');
    expect(options('Purpose')).toEqual(['Workers', 'Jobs', 'Replays']);
    expect(options('Credential')).toEqual(['None', 'Worker key', 'Jobs key', 'Service token', 'Client certificate']);
    expect(isDisabled(button('Approve'))).toBe(true);
  });

  it('lists the approvals and who changed them last', async () => {
    await open([A, B, C], undefined, { updated_at: '2026-01-05T10:00:00Z', updated_by: 'kim' });
    expect(rowTexts()).toEqual([
      ['https://a.example.com', 'Workers', 'Worker key'],
      ['https://b.example.com', 'Replays', 'Client certificate'],
      ['http://c.example.com:8080', 'Jobs', 'Service token'],
    ]);
    expect(section()!.textContent).not.toContain('No trusted Compute servers approved yet.');
    expect(section()!.querySelector('[data-last-changed]')!.textContent).toBe(
      `Last changed ${formatDateTime('2026-01-05T10:00:00.000Z')} by kim`,
    );
  });

  it('lists the blocked uses', async () => {
    await open([], undefined, {
      blocked: [
        { url: A.url, purpose: A.purpose, missing_approvals: [A.credential, B.credential], blocked_references: 3 },
        { url: C.url, purpose: C.purpose, missing_approvals: ['NEXUS_CREDENTIAL_NONE'] },
      ],
    });
    const box = section()!.querySelector('[data-blocked]')!;
    expect(box.querySelector('h3')!.textContent).toBe('Blocked Compute servers');
    expect(Array.from(box.querySelectorAll('void-row')).map((r) => r.textContent)).toEqual([
      'https://a.example.com: Workers (missing: Worker key, Client certificate; 3 pinned)',
      'http://c.example.com:8080: Jobs (missing: None; 0 pinned)',
    ]);
  });

  it('revokes an approval', async () => {
    const calls = await open([A, B]);
    await press(button('Revoke', rows()[1]!));
    expect(patches(calls)).toEqual([{ expected_revision: '7', remove: [B] }]);
    expect(rowTexts().map(([url]) => url)).toEqual([A.url]);
    expect(status()).toBe('Saved');
  });

  it('approves a server and empties the URL', async () => {
    const calls = await open([A]);
    fill(D);
    expect(isDisabled(button('Approve'))).toBe(false);
    click(button('Approve'));
    expect(isDisabled(button('Approve'))).toBe(true);
    expect(isDisabled(button('Revoke'))).toBe(true);
    await settle();
    expect(patches(calls)).toEqual([{ expected_revision: '7', add: [D_WIRE] }]);
    expect(rowTexts()[1]).toEqual(['https://d.example.com', 'Jobs', 'Jobs key']);
    expect(status()).toBe('Saved');
    expect(isDisabled(button('Approve'))).toBe(true);
  });

  it('tells those who may only read that they cannot change approvals', async () => {
    await open([A], (c) => (c.method === 'PATCH' ? problem(403, 'permission_denied') : undefined));
    await press(button('Revoke'));
    expect(alert()).toBe('Only admins can change trusted Compute servers.');
    expect(rows()).toHaveLength(1);
    expect(button('Try again')).toBeUndefined();
  });

  it('shows the latest approvals when they changed elsewhere, and saves on top of them', async () => {
    const calls = await open([A]);
    flow.origins = [A, B];
    flow.revision = 9;
    fill(D);
    await press(button('Approve'));
    expect(alert()).toBe('Approvals changed elsewhere. Reloaded the latest list.');
    expect(gets(calls)).toBe(2);
    expect(rows()).toHaveLength(2);
    await press(button('Approve'));
    expect(patches(calls)).toEqual([
      { expected_revision: '7', add: [D_WIRE] },
      { expected_revision: '9', add: [D_WIRE] },
    ]);
    expect(alert()).toBeUndefined();
    expect(rows()).toHaveLength(3);
  });

  it('asks to check a server that Flow does not take, until the form changes', async () => {
    await open([], (c) => (c.method === 'PATCH' ? problem(422, 'invalid_request') : undefined));
    fill(D);
    await press(button('Approve'));
    expect(alert()).toBe('Check the server URL, purpose, and credential and try again.');
    expect(button('Try again')).toBeUndefined();
    input(control('Compute server URL'), 'https://e.example.com');
    expect(alert()).toBeUndefined();
  });

  it('offers another try when a change fails', async () => {
    let fail = true;
    const calls = await open([A], (c) => (fail && c.method === 'PATCH' ? failure : undefined));
    await press(button('Revoke'));
    expect(alert()).toBe('Could not update trusted Compute servers.');
    expect(rows()).toHaveLength(1);
    fail = false;
    await press(button('Try again'));
    expect(patches(calls)).toEqual([
      { expected_revision: '7', remove: [A] },
      { expected_revision: '7', remove: [A] },
    ]);
    expect(rows()).toHaveLength(0);
    expect(status()).toBe('Saved');
  });
});

describe('createNexusOriginsStore', () => {
  it('sends one change at a time, each with the revision of the one before', async () => {
    const calls = serve([]);
    const { store, dispose } = createRoot((dispose) => ({ store: createNexusOriginsStore(), dispose }));
    await settle();
    const first = store.approve({ url: 'https://a.example.com', purpose: NexusPurpose.WORKERS, credential: NexusCredential.WORKER_KEY });
    const second = store.revoke({ url: 'https://a.example.com', purpose: NexusPurpose.WORKERS, credential: NexusCredential.WORKER_KEY });
    expect(patches(calls)).toHaveLength(1);
    expect(await Promise.all([first, second])).toEqual([{ kind: 'saved' }, { kind: 'saved' }]);
    expect(patches(calls)).toEqual([
      { expected_revision: '7', add: [A] },
      { expected_revision: '8', remove: [A] },
    ]);
    dispose();
  });
});
