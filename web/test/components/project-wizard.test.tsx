// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { ProvisioningErrorCode, ProvisioningRunState, ProvisioningStepState } from '@workfort/proto';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../../src/index';
import { BUSY_ATTR } from '../../src/lib/busy';
import { FakeProvisioning, FakeSocket, refuse, TOKEN } from '../fake-provisioning';
import { check, click, input, mockFetch, tick, type Call } from '../helpers';

const FORT = '/forts/main';
const WIZARD = `${FORT}/flow/projects/new`;
const PLANS = `${FORT}/api/flow/v1/project-plans`;
const RUNS = `${FORT}/api/flow/v1/project-provisionings`;
const TEAMS = `${FORT}/api/hive/v1/provisioning/teams`;
const SOURCES = `${FORT}/api/combine/api/v1/import-sources`;

let el: HTMLElement;
let fake: FakeProvisioning;
let calls: Call[];

const $ = (sel: string) => el.querySelector(sel);
const button = (text: string) => Array.from(el.querySelectorAll('void-button')).find((b) => b.textContent?.trim() === text) as (HTMLElement & { disabled?: boolean }) | undefined;
const heading = () => $('h2')?.textContent;
const sent = (method: string, url: string) => calls.filter((c) => c.method === method && c.url === url).map((c) => c.body as any);
const disabled = (b: (HTMLElement & { disabled?: boolean }) | undefined) => !!b && (b.disabled === true || b.hasAttribute('disabled'));
const settle = async () => { await tick(); flush(); };
const press = async (text: string) => { click(button(text)); await settle(); };
const pick = (name: string, value: string) => input($(`select[name="${name}"]`), value);

async function open(route = WIZARD) {
  window.history.replaceState(null, '', route);
  mount(el, { fort: 'main', apiBase: `${FORT}/api/flow`, connected: true, route });
  await settle();
}

async function toRepository() {
  input($('void-input[name="name"]'), 'Tide Map');
  await press('Next');
  pick('team', 'team-1');
  await press('Next');
}

beforeEach(() => {
  el = document.createElement('div');
  document.body.append(el);
  fake = new FakeProvisioning(FORT);
  calls = mockFetch(fake.handle);
  FakeSocket.all = [];
  vi.stubGlobal('WebSocket', FakeSocket);
});
afterEach(() => {
  unmount(el);
  el.remove();
  vi.unstubAllGlobals();
  window.history.replaceState(null, '', '/');
});

describe('project wizard: choices and plan', () => {
  it('plans what was chosen, shows it, and starts it', async () => {
    await open();
    expect($('h1')?.textContent).toBe('New project');
    expect(el.textContent).toContain('Set up a team, board, repo, and chat channel.');
    expect(heading()).toBe('Basics');
    expect(disabled(button('Next'))).toBe(true);
    input($('void-input[name="name"]'), 'Tide Map');
    input($('void-input[name="description"]'), 'Tides of the bay');
    pick('template', 'tpl_a');
    await press('Next');

    expect(heading()).toBe('Team');
    expect(disabled(button('Next'))).toBe(true);
    pick('team', 'team-1');
    pick('lead-role', 'role-dev');
    await press('Next');

    expect(heading()).toBe('Repository');
    expect(Array.from(el.querySelectorAll('select[name="source"] option')).map((o) => o.textContent)).toEqual(['No repository', 'New empty repository', 'Import from GitHub']);
    await press('Next');

    expect(sent('POST', PLANS)).toEqual([{ choices: {
      team_id: 'team-1', display_name: 'Tide Map', slug: 'tide-map', description: 'Tides of the bay',
      repository: {
        name: 'tide-map', empty: {}, audience: 'AUDIENCE_SCOPE_TEAM', merge_policy: 'MERGE_POLICY_HUMAN_ONLY',
        publication_approval_mode: 'PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE',
      },
      channel: { name: 'tide-map', audience: 'AUDIENCE_SCOPE_TEAM', handle: 'tide-map' },
      board: { name: 'Tide Map', template_id: 'tpl_a' },
      agents: [{ agent_id: 'tide-map-lead', name: 'tide-map-lead', role_id: 'role-dev' }],
    } }]);
    expect(heading()).toBe('Review');
    expect(el.textContent).toContain('Check the plan below before starting.');
    expect($('[data-review]')?.textContent).toContain('Access requests');
    expect($('[data-component="repository"]')?.textContent).toContain('Everyone in team Platform');

    await press('Create project');
    expect(sent('POST', RUNS)[0]).toMatchObject({ plan_id: 'plan_1' });
    expect(heading()).toBe('Progress');
    expect(`${window.location.pathname}${window.location.search}`).toBe(`${WIZARD}?run=${fake.runs[0]!.runId}`);
  });

  it('suggests the workflow and the role, and can leave out the repository or share it with the fort', async () => {
    await open();
    await toRepository();
    check($('void-checkbox[name="keep-private"]'), false);
    await press('Next');
    expect(sent('POST', PLANS)[0].choices).toMatchObject({
      board: { template_id: 'tpl_b' }, agents: [{ role_id: 'role-lead' }], repository: { audience: 'AUDIENCE_SCOPE_FORT' },
    });
    await press('Back');
    pick('source', 'none');
    expect($('void-checkbox[name="keep-private"]')).toBeNull();
    await press('Next');
    expect(sent('POST', PLANS)[1].choices.repository).toBeUndefined();
  });

  it('creates a new team once, and uses it', async () => {
    await open();
    input($('void-input[name="name"]'), 'Tide Map');
    await press('Next');
    check($('void-checkbox[name="new-team"]'));
    expect($('select[name="team"]')).toBeNull();
    expect(disabled(button('Next'))).toBe(true);
    input($('void-input[name="team-name"]'), 'Tides');
    await press('Next');
    fake.override['POST /flow/v1/project-plans'] = () => { delete fake.override['POST /flow/v1/project-plans']; return refuse(503, ProvisioningErrorCode.UNAVAILABLE, 'Hive is away.'); };
    await press('Next');
    expect(sent('POST', TEAMS)).toEqual([{ idempotency_key: expect.any(String), team: { name: 'Tides', display_name: 'Tides' } }]);
    expect($('[data-error="setup"]')?.textContent).toBe('Could not build project plan.Hive is away.');
    await press('Try again');
    expect(sent('POST', TEAMS)).toHaveLength(1);
    expect(sent('POST', PLANS)[1].choices.team_id).toBe('team-new');
    expect($('[data-review]')?.textContent).toContain('Tides');
  });

  it('does not start a plan that is blocked, and says why', async () => {
    fake.onPlan = (p) => { p.canStart = false; p.components[1]!.blockedReasons = [{ $typeName: 'workfort.common.v1.BlockedReason', code: 'taken', field: '', message: 'The name is taken.' }]; };
    await open();
    await toRepository();
    await press('Next');
    expect($('[data-component="repository"]')?.textContent).toContain('The name is taken.');
    expect(disabled(button('Create project'))).toBe(true);
  });

  it('holds the busy flag from the first change until the setup runs', async () => {
    await open();
    expect(el.hasAttribute(BUSY_ATTR)).toBe(false);
    await toRepository();
    expect(el.getAttribute(BUSY_ATTR)).toBe('true');
    await press('Next');
    await press('Create project');
    expect(el.hasAttribute(BUSY_ATTR)).toBe(false);
  });
});

describe('project wizard: GitHub token', () => {
  async function toImport(repository = 'sea/map') {
    await open();
    await toRepository();
    pick('source', 'github');
    input($('void-input[name="repository"]'), repository);
  }
  const withToken = () => calls.filter((c) => JSON.stringify([c.url, c.body ?? null]).includes(TOKEN));

  it('sends the token to Combine only; Flow gets the reference', async () => {
    await toImport();
    expect($('void-field[label="GitHub token"]')?.getAttribute('helper')).toBe('Sent only to Combine. Never sent to Flow.');
    input($('void-input[name="token"]'), TOKEN);
    await press('Next');
    expect(sent('POST', SOURCES)).toEqual([{ source_url: 'https://github.com/sea/map', token: TOKEN, team_id: 'team-1' }]);
    expect(sent('POST', PLANS)[0].choices.repository.import_ref).toBe('imp_1');
    await press('Create project');
    fake.finish(fake.runs[0]!);
    FakeSocket.last.onopen!();
    await settle();

    expect(withToken().map((c) => c.url)).toEqual([SOURCES]);
    expect(calls.filter((c) => c.url.includes('/api/flow/')).length).toBeGreaterThan(3);
    expect(JSON.stringify([{ ...localStorage }, { ...sessionStorage }, window.location.href, el.innerHTML])).not.toContain(TOKEN);
    // The setup uses the reference, so closing the wizard doesn't withdraw it.
    unmount(el);
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false);
  });

  it('imports a public repository without Combine being asked', async () => {
    await toImport('https://github.com/sea/map.git');
    await press('Next');
    expect(sent('POST', SOURCES)).toHaveLength(0);
    expect(sent('POST', PLANS)[0].choices.repository.public_url).toBe('https://github.com/sea/map');
  });

  it('refuses an address with a token in it', async () => {
    await toImport(`https://${TOKEN}@github.com/sea/map`);
    expect(disabled(button('Next'))).toBe(true);
  });

  it('keeps the reference while it fits, and withdraws it when the wizard closes', async () => {
    await toImport();
    input($('void-input[name="token"]'), TOKEN);
    await press('Next');
    await press('Back');
    await press('Next');
    expect(sent('POST', SOURCES)).toHaveLength(1);
    unmount(el);
    expect(sent('DELETE', `${SOURCES}/imp_1`)).toHaveLength(1);
  });

  it('withdraws a reference that arrives after the wizard closed', async () => {
    await toImport();
    input($('void-input[name="token"]'), TOKEN);
    click(button('Next'));
    unmount(el);
    await tick();
    expect(sent('DELETE', `${SOURCES}/imp_1`)).toHaveLength(1);
  });

  it('forgets the token when the source changes', async () => {
    await toImport();
    input($('void-input[name="token"]'), TOKEN);
    pick('source', 'empty');
    pick('source', 'github');
    await press('Next');
    expect(withToken()).toHaveLength(0);
  });
});

describe('project wizard: errors', () => {
  it('says that the options could not be loaded, and loads them again', async () => {
    fake.override['GET /hive/v1/roles'] = () => { delete fake.override['GET /hive/v1/roles']; return { status: 502, body: {} }; };
    await open();
    expect($('[data-error="options"]')?.textContent).toBe('Could not load setup options.');
    expect(heading()).toBeUndefined();
    await press('Try again');
    expect(heading()).toBe('Basics');
  });

  it('sends the same start again after a lost answer', async () => {
    await open();
    await toRepository();
    await press('Next');
    fake.override['POST /flow/v1/project-provisionings'] = () => { delete fake.override['POST /flow/v1/project-provisionings']; return { status: 502, body: {} }; };
    await press('Create project');
    expect($('[data-error="setup"]')?.textContent).toBe('Could not start project setup.');
    await press('Try again');
    const [first, second] = sent('POST', RUNS);
    expect(second).toEqual(first);
    expect(heading()).toBe('Progress');
  });

  it('makes a new plan when the old one can no longer start', async () => {
    await open();
    await toRepository();
    await press('Next');
    fake.override['POST /flow/v1/project-provisionings'] = () => { delete fake.override['POST /flow/v1/project-provisionings']; return refuse(409, ProvisioningErrorCode.PLAN_EXPIRED, 'The plan expired.'); };
    await press('Create project');
    expect($('[data-error="setup"]')?.textContent).toContain('The plan expired.');
    expect(disabled(button('Create project'))).toBe(true);
    await press('Try again');
    expect(sent('POST', PLANS)).toHaveLength(2);
    expect(sent('POST', RUNS)).toHaveLength(1);
    await press('Create project');
    expect(sent('POST', RUNS)[1].plan_id).not.toBe(sent('POST', RUNS)[0].plan_id);
  });
});

describe('project setup: progress', () => {
  const { SUCCEEDED, WAITING_FOR_USER, FAILED_RETRYABLE } = ProvisioningStepState;
  const status = (step: string) => $(`[data-step="${step}"] [data-status]`)?.textContent;
  const runBadge = () => $('[data-status="run"]')?.textContent;

  it('lists setups that are not finished, and opens one', async () => {
    const run = fake.addRun();
    await open();
    expect($('[data-active-runs]')?.textContent).toContain('Tide map');
    click($(`[data-run-link="${run.runId}"]`));
    await settle();
    expect(window.location.search).toBe(`?run=${run.runId}`);
    expect(runBadge()).toBe('Running');
  });

  it('follows the stream, answers its ping, and reads the run after a missed event', async () => {
    const run = fake.addRun();
    await open(`${WIZARD}?run=${run.runId}`);
    expect(FakeSocket.last.url).toBe(`ws://${window.location.host}${FORT}/ws/flow/v1/notifications/subscribe`);
    expect(status('repository')).toBe('Running');
    expect(status('channel')).toBeUndefined();
    // The repository and the channel have the same name.
    expect($('[data-step="channel"]')?.textContent).toBe('tide-mapchannel');
    FakeSocket.last.frame({ type: 'ping' });
    expect(FakeSocket.last.sent).toEqual([{ type: 'pong' }]);

    const reads = () => sent('GET', `${RUNS}/${run.runId}`).length;
    const before = reads();
    FakeSocket.last.frame(fake.set(run, { repository: SUCCEEDED }, ProvisioningRunState.RUNNING));
    flush();
    expect(status('repository')).toBe('Done');
    expect(reads()).toBe(before);

    fake.set(run, { channel: SUCCEEDED }, ProvisioningRunState.RUNNING);
    FakeSocket.last.frame(fake.finish(run));
    await settle();
    expect(reads()).toBe(before + 1);
    expect(runBadge()).toBe('Done');
    expect(FakeSocket.last.closed).toBe(true);
    expect(button('Cancel')).toBeUndefined();
  });

  it('reads the run and connects again after the stream is lost', async () => {
    const run = fake.addRun();
    await open(`${WIZARD}?run=${run.runId}`);
    vi.useFakeTimers();
    try {
      fake.finish(run);
      FakeSocket.last.onclose!();
      await vi.advanceTimersByTimeAsync(3100);
      flush();
      expect(runBadge()).toBe('Done');
    } finally {
      vi.useRealTimers();
    }
  });

  it('opens what was made within the fort', async () => {
    const run = fake.addRun();
    fake.finish(run);
    await open(`${WIZARD}?run=${run.runId}`);
    const routes: string[] = [];
    const listener = (e: Event) => routes.push((e as CustomEvent<string>).detail);
    window.addEventListener('workfort:open-route', listener);
    await press('Open repository');
    await press('Open channel');
    window.removeEventListener('workfort:open-route', listener);
    expect(routes).toEqual([`${FORT}/combine/repos/tide-map`, `${FORT}/chat?channel=chan%201`]);
    click(button('Open board'));
    expect(`${window.location.pathname}${window.location.search}`).toBe(`${FORT}/flow/work-items?view=board&instance_id=ins_1`);
  });

  it('shows who would see a waiting step, asks again on Refresh, and confirms exactly that', async () => {
    const run = fake.addRun();
    fake.set(run, { repository: WAITING_FOR_USER }, ProvisioningRunState.WAITING_FOR_USER, ProvisioningErrorCode.CONFIRMATION_REQUIRED);
    await open(`${WIZARD}?run=${run.runId}`);
    const step = `${RUNS}/${run.runId}/steps/repository`;
    expect(runBadge()).toBe('Waiting for confirmation');
    expect($('[data-audience]')?.textContent).toBe('Everyone in team Platform');
    await press('Refresh');
    expect(sent('POST', `${step}/confirmation`)).toHaveLength(2);
    await press('Confirm');
    expect(sent('POST', `${step}/confirm`)).toEqual([{ confirmation_id: 'conf_3', idempotency_key: expect.any(String) }]);
    expect(status('repository')).toBe('Running');
    expect($('[data-confirmation]')).toBeNull();
  });

  it('reads a private repository again when its reference ended, with the token for Combine only', async () => {
    const run = fake.addRun();
    fake.set(run, { repository: WAITING_FOR_USER }, ProvisioningRunState.WAITING_FOR_USER, ProvisioningErrorCode.IMPORT_REF_INVALID);
    await open(`${WIZARD}?run=${run.runId}`);
    expect(disabled(button('Refresh'))).toBe(true);
    input($('void-input[name="repository"]'), 'sea/map');
    input($('void-input[name="token"]'), TOKEN);
    await press('Refresh');
    const asked = sent('POST', `${RUNS}/${run.runId}/steps/repository/confirmation`);
    expect(asked).toHaveLength(1);
    expect(asked[0].proposed_inputs).toEqual({ audience: 'AUDIENCE_SCOPE_TEAM', replacement_import_ref: expect.stringMatching(/^imp_/) });
    await press('Confirm');
    expect(status('repository')).toBe('Running');
    expect(calls.filter((c) => JSON.stringify(c).includes(TOKEN)).map((c) => c.url)).toEqual([SOURCES]);
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false);
  });

  it('retries a failed step', async () => {
    const run = fake.addRun();
    fake.set(run, { repository: FAILED_RETRYABLE }, ProvisioningRunState.PARTIAL);
    await open(`${WIZARD}?run=${run.runId}`);
    expect(status('repository')).toBe('Failed');
    expect($('[data-step="repository"]')?.textContent).toContain('Combine says why.');
    await press('Retry');
    expect(sent('POST', `${RUNS}/${run.runId}/steps/repository/retry`)).toHaveLength(1);
    expect(status('repository')).toBe('Running');
  });

  it('shows why an action was refused, and cancels', async () => {
    const run = fake.addRun();
    await open(`${WIZARD}?run=${run.runId}`);
    const path = `POST /flow/v1/project-provisionings/${run.runId}/cancel`;
    fake.override[path] = () => { delete fake.override[path]; return refuse(403, ProvisioningErrorCode.UNSPECIFIED, 'Not yours.'); };
    await press('Cancel');
    expect($('[data-error="run"]')?.textContent).toBe('Not yours.');
    await press('Cancel');
    const [first, second] = sent('POST', `${RUNS}/${run.runId}/cancel`);
    expect(second).toEqual(first);
    expect(runBadge()).toBe('Cancelled');
    expect(button('Open repository')).toBeUndefined();
  });

  it('says that a setup can not be read, and tries again', async () => {
    await open(`${WIZARD}?run=gone`);
    expect($('[data-error="run"]')?.textContent).toBe('Failed');
    fake.addRun({ runId: 'gone' });
    expect(FakeSocket.all).toHaveLength(0);
    await press('Try again');
    expect(runBadge()).toBe('Running');
    // It is followed from here on.
    FakeSocket.last.frame(fake.finish(fake.runs[0]!));
    flush();
    expect(runBadge()).toBe('Done');
  });
});
