// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { ProvisioningErrorCode, ProvisioningRunState, ProvisioningStepState, RepoVisibility } from '@workfort/proto';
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
const GRANTS = `${FORT}/api/combine/api/v1/forge-grants`;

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
    expect(Array.from(el.querySelectorAll('select[name="source"] option')).map((o) => o.textContent)).toEqual(['No repository', 'New empty repository', 'Import from GitHub', 'Contribute through a fork', 'Create on GitHub']);
    await press('Next');

    expect(sent('POST', PLANS)).toEqual([{ choices: {
      team_id: 'team-1', display_name: 'Tide Map', slug: 'tide-map', description: 'Tides of the bay',
      repository: {
        name: 'tide-map', empty: {}, audience: 'AUDIENCE_SCOPE_TEAM', merge_policy: 'MERGE_POLICY_HUMAN_ONLY',
        publication_approval_mode: 'PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE',
      },
      channel: { name: 'tide-map', audience: 'AUDIENCE_SCOPE_TEAM', handle: 'tide-map' },
      board: { name: 'Tide Map', template_id: 'tpl_a' },
      agents: [
        { agent_id: 'tide-map-lead', name: 'tide-map-lead', role_id: 'role-dev' },
        { agent_id: 'tide-map-dev', name: 'tide-map-dev', role_id: 'role-dev' },
      ],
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
    pick('repository-audience', 'fort');
    await press('Next');
    expect(sent('POST', PLANS)[0].choices).toMatchObject({
      board: { template_id: 'tpl_b' }, agents: [{ role_id: 'role-lead' }, { role_id: 'role-dev' }], repository: { audience: 'AUDIENCE_SCOPE_FORT' },
    });
    await press('Back');
    pick('source', 'none');
    expect($('select[name="repository-audience"]')).toBeNull();
    expect($('select[name="merge"]')).toBeNull();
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
    expect($('void-field[label="GitHub token"] > void-field-helper')?.textContent).toBe('Sent only to Assets. Never sent to Workflows.');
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

describe('project wizard: agents and audiences', () => {
  const texts = (name: string) => Array.from(el.querySelectorAll(`select[name="${name}"] option`)).map((o) => o.textContent);
  const caption = (name: string) => $(`void-checkbox[name="${name}"]`)?.closest('void-field')?.querySelector('void-field-helper')?.textContent;

  async function toTeam() {
    await open();
    input($('void-input[name="name"]'), 'Tide Map');
    await press('Next');
    pick('team', 'team-1');
  }

  it('adds a dev agent unless that is switched off', async () => {
    await toTeam();
    expect($('void-checkbox[name="add-dev"]')?.hasAttribute('checked')).toBe(true);
    expect(($('select[name="dev-role"]') as HTMLSelectElement).value).toBe('role-dev');
    check($('void-checkbox[name="add-dev"]'), false);
    expect($('select[name="dev-role"]')).toBeNull();
    await press('Next');
    await press('Next');
    expect(sent('POST', PLANS)[0].choices.agents).toEqual([{ agent_id: 'tide-map-lead', name: 'tide-map-lead', role_id: 'role-lead' }]);
  });

  it('assigns the project Lead', async () => {
    await toTeam();
    expect($('[data-agents] h2')?.textContent).toBe('Agents');
    expect(caption('assign-lead')).toBe('Gives the lead agent oversight of this project.');
    expect(caption('add-dev')).toBe('Runs automated worker tasks on the board.');
    check($('void-checkbox[name="assign-lead"]'));
    await press('Next');
    pick('merge', 'lead');
    await press('Next');
    expect(sent('POST', PLANS)[0].choices).toMatchObject({
      repository: { merge_policy: 'MERGE_POLICY_LEAD_APPROVES' },
      agents: [
        { agent_id: 'tide-map-lead', name: 'tide-map-lead', role_id: 'role-lead', is_project_lead: true },
        { agent_id: 'tide-map-dev', name: 'tide-map-dev', role_id: 'role-dev' },
      ],
    });
    expect($('[data-review]')?.textContent).toContain('Lead approves');
  });

  it('needs a role for the dev agent', async () => {
    fake.override['GET /hive/v1/roles'] = () => ({ status: 200, body: [{ ID: 'role-lead', Name: 'Project Lead' }] });
    await toTeam();
    expect(disabled(button('Next'))).toBe(true);
    pick('dev-role', 'role-lead');
    expect(disabled(button('Next'))).toBe(false);
  });

  it.each([['members', 'MEMBERS', 'team', 'TEAM'], ['team', 'TEAM', 'fort', 'FORT'], ['fort', 'FORT', 'team', 'TEAM']])('sends the audience %s for the channel and its own for the repository', async (value, scope, repositoryValue, repositoryScope) => {
    await toTeam();
    const options = ['Only project members', 'Whole team', 'Everyone in the Fort'];
    expect(texts('channel-audience')).toEqual(options);
    pick('channel-audience', value);
    await press('Next');
    expect(texts('repository-audience')).toEqual(options.slice(1));
    pick('repository-audience', repositoryValue);
    await press('Next');
    const { channel, repository } = sent('POST', PLANS)[0].choices;
    expect([channel.audience, repository.audience]).toEqual([`AUDIENCE_SCOPE_${scope}`, `AUDIENCE_SCOPE_${repositoryScope}`]);
    // Flow refuses named members for a wider channel.
    expect(channel.members).toEqual(value === 'members' ? ['tide-map-lead', 'tide-map-dev'] : undefined);
  });

  it('lets only a person merge once the project has no Lead', async () => {
    await toTeam();
    check($('void-checkbox[name="assign-lead"]'));
    await press('Next');
    expect(texts('merge')).toEqual(['Humans only', 'Lead approves', 'Upstream only']);
    pick('merge', 'lead');
    await press('Back');
    check($('void-checkbox[name="assign-lead"]'), false);
    await press('Next');
    expect(($('select[name="merge"] option[value="lead"]') as HTMLOptionElement).disabled).toBe(true);
    expect(($('select[name="merge"] option[value="upstream"]') as HTMLOptionElement).disabled).toBe(true);
    await press('Next');
    expect(sent('POST', PLANS)[0].choices.repository.merge_policy).toBe('MERGE_POLICY_HUMAN_ONLY');
  });
});

describe('project wizard: GitHub grants', () => {
  const type = (name: string, value: string) => input($(`void-input[name="${name}"]`), value);
  const revoked = (id: string) => sent('POST', `${GRANTS}/${id}/revoke`);
  /** The token was sent, to Combine only, and is nowhere in the browser. */
  function tokenOnlyIn(...urls: string[]) {
    expect(calls.filter((c) => JSON.stringify([c.url, c.body ?? null]).includes(TOKEN)).map((c) => c.url)).toEqual(urls);
    expect(JSON.stringify([{ ...localStorage }, { ...sessionStorage }, window.location.href, el.innerHTML])).not.toContain(TOKEN);
  }
  async function choose(source: string) {
    await open();
    await toRepository();
    pick('source', source);
  }
  async function toFork() {
    await choose('fork');
    type('repository', 'sea/map');
    type('fork', 'ada/map');
    type('token', TOKEN);
  }
  async function toCreate() {
    await choose('create');
    type('owner', 'sea');
    type('token', TOKEN);
  }

  it('contributes through a fork, where only the upstream merges', async () => {
    await choose('fork');
    const publish = $('void-checkbox[name="publish"]')!;
    expect(publish.closest('void-field')?.querySelector('void-field-helper')?.textContent).toBe('Lets Workflows open pull requests on GitHub using your Assets grant.');
    expect(['checked', 'disabled'].every((a) => publish.hasAttribute(a))).toBe(true);
    expect(($('select[name="merge"]') as HTMLSelectElement).value).toBe('upstream');
    type('repository', 'sea/map');
    type('fork', 'https://github.com/Sea/map');
    type('token', TOKEN);
    expect(disabled(button('Next'))).toBe(true); // the upstream itself
    type('fork', 'ada/map');
    type('token', '');
    expect(disabled(button('Next'))).toBe(true);
    type('token', TOKEN);
    await press('Next');

    expect(sent('POST', GRANTS)).toEqual([{
      idempotency_key: expect.any(String), token: TOKEN, team_id: 'team-1',
      fork: { upstream_url: 'https://github.com/sea/map', fork_url: 'https://github.com/ada/map' },
      allowed_actions: ['FORGE_GRANT_ACTION_SYNC', 'FORGE_GRANT_ACTION_PUSH_BRANCH', 'FORGE_GRANT_ACTION_OPEN_PULL_REQUEST'],
      user_eligibility: 'FORGE_GRANT_ELIGIBILITY_OWNER_ONLY',
    }]);
    expect(sent('POST', PLANS)[0].choices.repository).toMatchObject({
      import_ref: 'imp_2', merge_policy: 'MERGE_POLICY_UPSTREAM_ONLY', forge_grant_id: 'grant_1',
      publication_approval_mode: 'PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE',
      publication_target: {
        provider: 'github', upstream_repo_id: '11', fork_repo_id: '22', fork_verified: true, upstream_base_ref: 'trunk',
        publishing_account_id: '7', publishing_account_login: 'ada', visibility: 'private', upstream_name: 'sea/map', fork_name: 'ada/map', fork_visibility: 'private',
      },
    });
    expect($('[data-publishing]')?.textContent).toContain('sea/map · @ada');
    await press('Create project');
    expect(heading()).toBe('Progress');
    tokenOnlyIn(GRANTS, SOURCES);
    unmount(el);
    expect(revoked('grant_1')).toHaveLength(0);
  });

  it('reads a public upstream without the token, and uses the chosen branch', async () => {
    fake.github.visibility = RepoVisibility.PUBLIC;
    await toFork();
    type('upstream-branch', 'next');
    await press('Next');
    expect(sent('POST', PLANS)[0].choices.repository).toMatchObject({
      public_url: 'https://github.com/sea/map', publication_target: { upstream_base_ref: 'next', visibility: 'public' },
    });
    expect($('[data-review]')?.textContent).toContain('GitHub visibilityPublic');
    tokenOnlyIn(GRANTS);
  });

  it('does not use a fork that Combine could not verify', async () => {
    fake.github.forkVerified = false;
    await toFork();
    await press('Next');
    expect($('[data-error="setup"]')?.textContent).toBe('Could not save GitHub grant.');
    expect(revoked('grant_1')).toHaveLength(1);
    expect(sent('POST', PLANS)).toHaveLength(0);
  });

  it('creates the repository on GitHub, and publishes only when asked to', async () => {
    await toCreate();
    pick('visibility', 'public');
    await press('Next');
    expect(sent('POST', GRANTS)[0]).toMatchObject({
      new_repository: { forge_url: 'https://github.com', namespace: 'sea', name: 'tide-map', visibility: 'REPO_VISIBILITY_PUBLIC' },
      allowed_actions: ['FORGE_GRANT_ACTION_CREATE_REPOSITORY', 'FORGE_GRANT_ACTION_SYNC'],
    });
    const repository = sent('POST', PLANS)[0].choices.repository;
    expect(repository).toMatchObject({ empty: { upstream: 'sea/tide-map' }, forge_grant_id: 'grant_1' });
    expect(repository.publication_target).toBeUndefined();

    await press('Back');
    check($('void-checkbox[name="publish"]'));
    await press('Next');
    expect(revoked('grant_1')).toHaveLength(1);
    expect(sent('POST', GRANTS)[1].allowed_actions).toContain('FORGE_GRANT_ACTION_OPEN_PULL_REQUEST');
    // It has no ID and no branch before it is created.
    const target = sent('POST', PLANS)[1].choices.repository.publication_target;
    expect(target).toMatchObject({ upstream_name: 'sea/tide-map', upstream_base_ref: 'main', visibility: 'public' });
    expect(target.upstream_repo_id).toBeUndefined();
    tokenOnlyIn(GRANTS, GRANTS);
  });

  it('publishes from an imported repository, where a Lead may merge', async () => {
    await open();
    input($('void-input[name="name"]'), 'Tide Map');
    await press('Next');
    pick('team', 'team-1');
    check($('void-checkbox[name="assign-lead"]'));
    await press('Next');
    pick('source', 'github');
    type('repository', 'sea/map');
    check($('void-checkbox[name="publish"]'));
    expect(disabled(button('Next'))).toBe(true); // needs a token
    type('token', TOKEN);
    pick('merge', 'lead');
    await press('Next');
    expect(sent('POST', GRANTS)[0]).toMatchObject({
      repository_url: 'https://github.com/sea/map', user_eligibility: 'FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS',
      allowed_actions: ['FORGE_GRANT_ACTION_SYNC', 'FORGE_GRANT_ACTION_PUSH_BRANCH', 'FORGE_GRANT_ACTION_OPEN_PULL_REQUEST', 'FORGE_GRANT_ACTION_MERGE'],
    });
    expect(sent('POST', PLANS)[0].choices.repository).toMatchObject({ merge_policy: 'MERGE_POLICY_LEAD_APPROVES', publication_target: { upstream_repo_id: '11' } });
    tokenOnlyIn(GRANTS, SOURCES);
  });

  it('does not start when the account can not publish there', async () => {
    fake.onPlan = (p) => { p.components.find((c) => c.kind === 'repository')!.canPublish = false; };
    await toFork();
    await press('Next');
    expect($('[data-publishing]')?.textContent).toContain('Failed');
    expect($('[data-publishing] [role="alert"]')?.textContent).toBe('This GitHub account cannot push to that repository.');
    expect(disabled(button('Create project'))).toBe(true);
  });

  describe('visibility', () => {
    const { PRIVATE, PUBLIC, UNSPECIFIED } = RepoVisibility;
    const box = (what: string) => $(`void-checkbox[name="allow-${what}"]`);
    const boxes = () => Array.from(el.querySelectorAll('[data-review] void-checkbox')).map((b) => b.textContent?.trim());
    const FORT_BOX = 'Allow everyone in the Fort to see this private import';
    const PUBLIC_BOX = 'Allow pull requests to be published publicly on GitHub';
    async function toImport() {
      await choose('github');
      type('repository', 'sea/map');
      type('token', TOKEN);
    }

    it('asks before a private import is shown to the whole Fort, and again for a new plan', async () => {
      await toImport();
      pick('repository-audience', 'fort');
      await press('Next');
      expect(boxes()).toEqual([FORT_BOX]);
      expect(disabled(button('Create project'))).toBe(true);
      check(box('fort'));
      expect(disabled(button('Create project'))).toBe(false);
      check(box('fort'), false);
      expect(disabled(button('Create project'))).toBe(true);
      check(box('fort'));
      await press('Back');
      await press('Next');
      expect(box('fort')?.hasAttribute('checked')).toBe(false);
      expect(disabled(button('Create project'))).toBe(true);
      check(box('fort'));
      await press('Create project');
      expect(heading()).toBe('Progress');
    });

    it('needs both when a private upstream is shown to the Fort and its fork is public', async () => {
      fake.github.forkVisibility = PUBLIC;
      await toFork();
      pick('repository-audience', 'fort');
      await press('Next');
      expect(boxes()).toEqual([FORT_BOX, PUBLIC_BOX]);
      check(box('fort'));
      expect(disabled(button('Create project'))).toBe(true);
      check(box('public'));
      expect(disabled(button('Create project'))).toBe(false);
    });

    it.each([['public', PUBLIC, [PUBLIC_BOX]], ['unknown', UNSPECIFIED, [PUBLIC_BOX]], ['private', PRIVATE, []]])('asks about pull requests in a repository that is %s', async (_, visibility, expected) => {
      fake.github.visibility = visibility;
      await toImport();
      check($('void-checkbox[name="publish"]'));
      await press('Next');
      expect(boxes()).toEqual(expected);
      expect(disabled(button('Create project'))).toBe(expected.length > 0);
    });

    it('does not ask for a team-only import, nor for a public one without pull requests', async () => {
      await toImport();
      await press('Next');
      expect(boxes()).toEqual([]);
      await press('Back');
      fake.github.visibility = PUBLIC;
      pick('repository-audience', 'fort');
      type('token', `${TOKEN}-2`);
      await press('Next');
      expect(boxes()).toEqual([]);
      expect(disabled(button('Create project'))).toBe(false);
    });

    it('does not send a failed start again once the permission is taken back', async () => {
      await toImport();
      pick('repository-audience', 'fort');
      await press('Next');
      check(box('fort'));
      fake.override['POST /flow/v1/project-provisionings'] = () => ({ status: 502, body: {} });
      await press('Create project');
      expect(disabled(button('Try again'))).toBe(false);
      check(box('fort'), false);
      expect(disabled(button('Try again'))).toBe(true);
    });
  });

  describe('standing consent', () => {
    const consent = () => $('void-checkbox[name="lead-publishes"]');
    async function toLedRepository(source: string) {
      await open();
      input($('void-input[name="name"]'), 'Tide Map');
      await press('Next');
      pick('team', 'team-1');
      check($('void-checkbox[name="assign-lead"]'));
      await press('Next');
      pick('source', source);
    }

    it('is only offered with a project Lead and publishing, and is never kept without them', async () => {
      await toLedRepository('github');
      expect(consent()).toBeNull();
      check($('void-checkbox[name="publish"]'));
      expect(consent()?.textContent?.trim()).toBe('Let the lead agent publish without asking each time');
      expect(consent()?.hasAttribute('checked')).toBe(false);
      check(consent());
      check($('void-checkbox[name="publish"]'), false);
      expect(consent()).toBeNull();
      check($('void-checkbox[name="publish"]'));
      expect(consent()?.hasAttribute('checked')).toBe(false);
      check(consent());
      await press('Back');
      check($('void-checkbox[name="assign-lead"]'), false);
      await press('Next');
      expect(consent()).toBeNull();
      await press('Back');
      check($('void-checkbox[name="assign-lead"]'));
      await press('Next');
      expect(consent()?.hasAttribute('checked')).toBe(false);
    });

    it.each(['github', 'fork', 'create'])('lets the Lead use the grant for %s only once it is given', async (source) => {
      await toLedRepository(source);
      if (source === 'create') type('owner', 'sea');
      else type('repository', 'sea/map');
      if (source === 'fork') type('fork', 'ada/map');
      else check($('void-checkbox[name="publish"]'));
      type('token', TOKEN);
      await press('Next');
      await press('Back');
      check(consent());
      await press('Next');
      expect(sent('POST', GRANTS).map((g) => g.user_eligibility)).toEqual(['FORGE_GRANT_ELIGIBILITY_OWNER_ONLY', 'FORGE_GRANT_ELIGIBILITY_PROJECT_LEADS']);
      expect(revoked('grant_1')).toHaveLength(1);
      expect(sent('POST', PLANS).map((p) => p.choices.repository.publication_approval_mode)).toEqual(['PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE', 'PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED']);
      expect($('[data-review]')?.textContent).toContain('Let the lead agent publish without asking each time');
    });
  });

  it('asks for the same grant again after a lost answer', async () => {
    await toCreate();
    fake.override['POST /combine/api/v1/forge-grants'] = () => { delete fake.override['POST /combine/api/v1/forge-grants']; return refuse(503, ProvisioningErrorCode.UNAVAILABLE, 'GitHub is away.'); };
    await press('Next');
    expect($('[data-error="setup"]')?.textContent).toBe('Could not save GitHub grant.GitHub is away.');
    await press('Try again');
    const [first, second] = sent('POST', GRANTS);
    expect(second).toEqual(first);
    expect(heading()).toBe('Review');
  });

  it('keeps a grant that still fits, and revokes it on request', async () => {
    await toCreate();
    expect(button('Revoke grant')).toBeUndefined();
    await press('Next');
    await press('Back');
    await press('Next');
    expect(sent('POST', GRANTS)).toHaveLength(1);
    await press('Back');
    const path = 'POST /combine/api/v1/forge-grants/grant_1/revoke';
    fake.override[path] = () => { delete fake.override[path]; return { status: 502, body: {} }; };
    await press('Revoke grant');
    expect($('[data-error="setup"]')?.textContent).toBe('Could not revoke GitHub grant.');
    await press('Try again');
    const [first, second] = revoked('grant_1');
    expect(second).toEqual(first);
    expect($('[data-error="setup"]')).toBeNull();
    expect(button('Revoke grant')).toBeUndefined();
    // The token is gone too.
    expect(disabled(button('Next'))).toBe(true);
    unmount(el);
    expect(revoked('grant_1')).toHaveLength(2);
  });

  it('revokes the grant when the wizard closes, also one that arrives later', async () => {
    await toCreate();
    await press('Next');
    unmount(el);
    expect(revoked('grant_1')).toHaveLength(1);

    calls.length = 0;
    await toCreate();
    click(button('Next'));
    unmount(el);
    await tick();
    expect(calls.filter((c) => c.url.startsWith(`${GRANTS}/`) && c.url.endsWith('/revoke'))).toHaveLength(1);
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
    await press('Cancel setup');
    expect($('[data-error="run"]')?.textContent).toBe('Not yours.');
    await press('Cancel');
    await press('Cancel setup');
    const [first, second] = sent('POST', `${RUNS}/${run.runId}/cancel`);
    expect(second).toEqual(first);
    expect(runBadge()).toBe('Cancelled');
    expect(button('Open repository')).toBeUndefined();
  });

  it('asks before it cancels, and shows that it is cancelling', async () => {
    const run = fake.addRun();
    await open(`${WIZARD}?run=${run.runId}`);
    const dialog = $('void-dialog')!;
    const cancels = () => sent('POST', `${RUNS}/${run.runId}/cancel`);
    expect(dialog.hasAttribute('open')).toBe(false);
    await press('Cancel');
    expect(dialog.hasAttribute('open')).toBe(true);
    expect($('void-dialog-title')?.textContent).toBe('Cancel project setup?');
    expect($('void-dialog-description')?.textContent).toBe('Stops remaining steps and removes untouched resources created so far.');
    await press('Keep running');
    expect(dialog.hasAttribute('open')).toBe(false);
    expect(cancels()).toHaveLength(0);

    await press('Cancel');
    click(button('Cancel setup'));
    flush();
    expect(runBadge()).toBe('Cancelling…');
    await settle();
    expect(cancels()).toHaveLength(1);
    expect(runBadge()).toBe('Cancelled');
  });

  it('shows Cancelling… while Flow cancels, and closes the question when the setup ends', async () => {
    const run = fake.addRun();
    await open(`${WIZARD}?run=${run.runId}`);
    await press('Cancel');
    FakeSocket.last.frame(fake.set(run, {}, ProvisioningRunState.CANCEL_REQUESTED));
    flush();
    expect(runBadge()).toBe('Cancelling…');
    expect($('void-dialog')?.hasAttribute('open')).toBe(false);
    expect(button('Cancel')).toBeUndefined();
  });

  it('takes back what the board may publish', async () => {
    fake.publishing = true;
    const run = fake.addRun();
    fake.finish(run);
    await open(`${WIZARD}?run=${run.runId}`);
    const POLICY = `${FORT}/api/flow/v1/instances/ins_1/publication-policy`;
    expect($('[data-publishing]')?.textContent).toContain('sea/map');
    const path = 'POST /flow/v1/instances/ins_1/publication-policy/revoke';
    fake.override[path] = () => { delete fake.override[path]; return { status: 502, body: {} }; };
    await press('Revoke grant');
    expect($('[data-error="publishing"]')?.textContent).toBe('Could not revoke GitHub grant.');
    await press('Revoke grant');
    const [first, second] = sent('POST', `${POLICY}/revoke`);
    expect(first).toEqual({ idempotency_key: expect.any(String) });
    expect(second).toEqual(first);
    expect($('[data-publishing]')).toBeNull();
    expect($('[data-error="publishing"]')).toBeNull();
  });

  it('shows nothing about publishing for a board that may not', async () => {
    const run = fake.addRun();
    fake.finish(run);
    await open(`${WIZARD}?run=${run.runId}`);
    expect(button('Revoke grant')).toBeUndefined();
    expect($('[data-error]')).toBeNull();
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
