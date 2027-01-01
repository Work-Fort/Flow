// SPDX-License-Identifier: Apache-2.0
// `/flow/projects/new`: set up a team, board, repository and channel, or come
// back to a setup that isn't finished (`?run=<id>`).
import { createSignal, flush, For, onCleanup, Show } from 'solid-js';
import { ComponentAvailability, ProvisioningErrorCode, RepoVisibility, type PlanProjectResponse, type RoleRecord, type TeamRecord } from '@workfort/proto';
import { timestampMs } from '@bufbuild/protobuf/wkt';
import { useBusy } from '../lib/busy';
import { eventChecked, eventValue, listen } from '../lib/events';
import { GrantAccess } from '../lib/grant-access';
import { ImportAccess } from '../lib/import-access';
import {
  audienceText,
  basicsReady,
  cannotPublish,
  choicesFor,
  consentAllowed,
  emptyDraft,
  exposures,
  githubURL,
  grantFor,
  mergeAllowed,
  mergeOf,
  needsToken,
  onGitHub,
  publishes,
  repositoryReady,
  runStatus,
  slugify,
  standingConsent,
  teamReady,
  type Audience,
  type Draft,
  type Exposure,
  type Merge,
  type RepositoryAudience,
  type RepositorySource,
} from '../lib/project-setup';
import { createResource } from '../lib/resource';
import { createProvisioningAPI, failureText, newKey, ProvisioningFailure, type ProvisioningAPI } from '../stores/provisioning';
import { ProjectRun } from './project-run';
import { CaptionedCheckbox, StatusBadge, TokenField } from './project-setup-parts';

interface Props {
  fort?: string;
  /** The setup to show. Without one, a new project is started. */
  runId?: string;
  onRun: (runId: string) => void;
  /** Leaves the wizard for the list of projects. */
  onBack: () => void;
  onOpenBoard: (instanceId: string) => void;
}

export function ProjectWizard(props: Props) {
  const api = createProvisioningAPI(props.fort);
  return (
    <>
      <void-page-head>
        <h1>New project</h1>
        <p>Set up a team, board, repo, and chat channel.</p>
      </void-page-head>
      <Show when={props.runId} keyed fallback={<Setup api={api} onRun={props.onRun} onBack={props.onBack} />}>
        {(id) => <ProjectRun api={api} fort={props.fort} runId={id} onOpenBoard={props.onOpenBoard} />}
      </Show>
    </>
  );
}

const SOURCES: { value: RepositorySource; label: string }[] = [
  { value: 'none', label: 'No repository' },
  { value: 'empty', label: 'New empty repository' },
  { value: 'github', label: 'Import from GitHub' },
  { value: 'fork', label: 'Contribute through a fork' },
  { value: 'create', label: 'Create on GitHub' },
];
const AUDIENCES: { value: Audience; label: string }[] = [
  { value: 'members', label: 'Only project members' },
  { value: 'team', label: 'Whole team' },
  { value: 'fort', label: 'Everyone in the Fort' },
];
const REPOSITORY_AUDIENCES = AUDIENCES.filter((a) => a.value !== 'members');
const EXPOSURES: Record<Exposure, string> = {
  fort: 'Allow everyone in the Fort to see this private import',
  public: 'Allow pull requests to be published publicly on GitHub',
};
const VISIBILITIES: { value: Draft['visibility']; label: string }[] = [
  { value: 'private', label: 'Private' },
  { value: 'public', label: 'Public' },
];
const MERGES: { value: Merge; label: string }[] = [
  { value: 'human', label: 'Humans only' },
  { value: 'lead', label: 'Lead approves' },
  { value: 'upstream', label: 'Upstream only' },
];
const labelOf = <T extends string>(list: { value: T; label: string }[], value: string) => list.find((e) => e.value === value)?.label ?? value;

const teamLabel = (t: TeamRecord) => t.displayName || t.name || t.slug;
/** A first suggestion, which the person sees and can change. */
const suggest = <T extends { id: string }>(list: T[], fits: (entry: T) => boolean) => list.find(fits)?.id ?? '';

type Page = 'basics' | 'team' | 'repository' | 'review';
const PAGES: Page[] = ['basics', 'team', 'repository', 'review'];

interface Failure {
  label:
    | 'Could not build project plan.'
    | 'Could not start project setup.'
    | 'Could not save GitHub grant.'
    | 'Could not revoke GitHub grant.';
  detail: string;
}

function Setup(props: { api: ProvisioningAPI; onRun: (runId: string) => void; onBack: () => void }) {
  const { api } = props;
  const access = new ImportAccess(api);
  const [granted, setGranted] = createSignal(false, { ownedWrite: true });
  const grants = new GrantAccess(api, setGranted);
  const aborter = new AbortController();
  const [draft, setDraft] = createSignal<Draft>(emptyDraft());
  // Only in memory, and only until the setup starts or the wizard closes.
  const [token, setToken] = createSignal('');
  const [edited, setEdited] = createSignal(false);
  const [page, setPage] = createSignal<Page>('basics');
  const [working, setWorking] = createSignal<'' | 'plan' | 'start' | 'revoke'>('');
  const [failure, setFailure] = createSignal<Failure | null>(null);
  // `key` stays the same when the start of this plan is sent again.
  const [planned, setPlanned] = createSignal<{ plan: PlanProjectResponse; key: string; exposes: Exposure[] } | null>(null);
  // Belongs to the plan: a new one asks again.
  const [allowed, setAllowed] = createSignal<Exposure[]>([]);
  // Flow won't start this plan any more: it needs a new one.
  const [stale, setStale] = createSignal(false);
  let root: HTMLElement | undefined;
  let askedTeam = { name: '', key: '' };

  const abandon = () => {
    access.abandon();
    grants.abandon();
  };
  /** The setup may use them from now on, so closing the wizard must not withdraw them. */
  const handOver = () => {
    access.started();
    grants.started();
  };
  onCleanup(() => {
    aborter.abort();
    abandon();
  });
  useBusy(() => edited());

  const [options, { mutate: setOptions, refetch }] = createResource(async () => {
    const { signal } = aborter;
    const [templates, roles, teams, runs] = await Promise.all([
      api.listTemplates(signal),
      api.listRoles(signal),
      api.listTeams(signal),
      api.listActiveRuns(signal),
    ]);
    setDraft((d) => ({
      ...d,
      templateId: d.templateId || suggest(templates, (t) => /sdlc/i.test(t.key)),
      leadRole: d.leadRole || suggest(roles, (r) => /\blead\b/i.test(r.name)),
      devRole: d.devRole || suggest(roles, (r) => /\bdev(eloper)?\b/i.test(r.name)),
    }));
    return { templates, roles, teams, runs };
  });

  function change(part: Partial<Draft>) {
    setDraft((d) => {
      const next = { ...d, ...part };
      // Consent never comes back by itself with the choices that it was given for.
      return consentAllowed(next) ? next : { ...next, leadPublishes: false };
    });
    setEdited(true);
    setFailure(null);
  }

  function changeToken(value: string) {
    setToken(value);
    setEdited(true);
    setFailure(null);
  }

  function goTo(next: Page) {
    setPage(next);
    flush();
    // The heading of the new page: where reading goes on.
    root?.querySelector<HTMLElement>('h2[tabindex]')?.focus();
  }

  const ready = () => {
    const d = draft();
    const hasToken = token().trim() !== '';
    return { basics: basicsReady(d), team: teamReady(d), repository: repositoryReady(d, hasToken), review: false }[page()];
  };

  function back() {
    setFailure(null);
    const at = PAGES.indexOf(page());
    if (at === 0) props.onBack();
    else goTo(PAGES[at - 1]!);
  }

  function next() {
    if (page() === 'repository') void plan();
    else goTo(PAGES[PAGES.indexOf(page()) + 1]!);
  }

  /** `during` names another failure for the part that comes next. */
  async function work(what: 'plan' | 'start' | 'revoke', label: Failure['label'], call: (during: (label: Failure['label']) => void) => Promise<void>) {
    if (working()) return;
    setWorking(what);
    setFailure(null);
    try {
      await call((next) => { label = next; });
    } catch (e) {
      setFailure({ label, detail: failureText(e) });
    } finally {
      setWorking('');
      // The wizard closed meanwhile: withdraw what was made for it.
      if (aborter.signal.aborted) abandon();
    }
  }

  /** A new team is made now, since a plan needs one that exists. */
  async function ensureTeam(d: Draft): Promise<string> {
    if (!d.newTeam) return d.teamId;
    const name = d.teamName.trim();
    if (askedTeam.name !== name) askedTeam = { name, key: newKey() };
    const team = await api.createTeam(name, askedTeam.key);
    setOptions((o) => o && { ...o, teams: [...o.teams.filter((t) => t.id !== team.id), team] });
    setDraft((now) => ({ ...now, teamId: team.id, newTeam: false, teamName: '' }));
    return team.id;
  }

  const plan = () =>
    work('plan', 'Could not build project plan.', async (during) => {
      const d = draft();
      const secret = token().trim();
      const teamId = await ensureTeam(d);
      during('Could not save GitHub grant.');
      const grant = await grants.ensure(grantFor(d, teamId), secret);
      during('Could not build project plan.');
      // The content of a fork comes from its upstream. A public one is read without the token.
      const target = grant?.target;
      const open = (d.source === 'fork' ? target?.upstreamVisibility : target?.visibility) === RepoVisibility.PUBLIC;
      const sourceUrl = (d.source === 'github' || d.source === 'fork') && !open ? githubURL(d.repository) : null;
      const source = await access.ensure(sourceUrl && secret ? { sourceUrl, teamId, token: secret } : null);
      const answer = await api.planProject(choicesFor(d, teamId, { source, grant }));
      if (aborter.signal.aborted) return;
      setPlanned({ plan: answer, key: newKey(), exposes: exposures(answer, source) });
      setAllowed([]);
      setStale(false);
      goTo('review');
    });

  const startable = () => {
    const now = planned();
    return !!now && !stale() && now.plan.canStart && !cannotPublish(now.plan) && now.exposes.every((e) => allowed().includes(e));
  };

  const start = () =>
    work('start', 'Could not start project setup.', async () => {
      const now = planned();
      if (!now) return;
      if (now.plan.expiresAt && timestampMs(now.plan.expiresAt) <= Date.now()) {
        setStale(true);
        throw new ProvisioningFailure(0);
      }
      try {
        const run = await api.startRun(now.plan.planId, now.key);
        handOver();
        setToken('');
        setEdited(false);
        if (!aborter.signal.aborted) props.onRun(run.runId);
      } catch (e) {
        const { PLAN_EXPIRED, PLAN_CONSUMED, CONFIRMATION_REQUIRED } = ProvisioningErrorCode;
        // It may have started although the answer got lost: then the setup uses what Combine gave.
        if (!(e instanceof ProvisioningFailure) || e.status === 0 || e.status >= 500) handOver();
        if (e instanceof ProvisioningFailure && [PLAN_EXPIRED, PLAN_CONSUMED, CONFIRMATION_REQUIRED].includes(e.code)) setStale(true);
        throw e;
      }
    });

  const revoke = () =>
    work('revoke', 'Could not revoke GitHub grant.', async () => {
      await grants.revoke();
      setToken('');
      setDraft((d) => ({ ...d, publish: false, leadPublishes: false }));
    });

  function tryAgain() {
    if (failure()?.label === 'Could not revoke GitHub grant.') void revoke();
    else if (page() === 'review' && !stale()) void start();
    else void plan();
  }

  return (
    <Show
      when={options()}
      fallback={
        <Show when={options.error && !options.loading} fallback={<void-skeleton shape="text" />}>
          <void-stack>
            <void-banner color="error" role="alert" data-error="options">
              <void-banner-title>Could not load setup options.</void-banner-title>
              <void-banner-description>{failureText(options.error)}</void-banner-description>
            </void-banner>
            <void-actions>
              <void-button variant="outline" onClick={() => void refetch()}>Try again</void-button>
            </void-actions>
          </void-stack>
        </Show>
      }
    >
      {(o) => (
        <void-stack ref={(el: HTMLElement) => { root = el; }} inert={working() !== ''} data-page={page()}>
          <Show when={page() === 'basics'}>
            {/* Setups that aren't finished come first, whatever device they were started on. */}
            <Show when={o().runs.length > 0}>
              <void-section data-active-runs>
                <void-section-head><h2>Progress</h2></void-section-head>
                <void-rows>
                  <For each={o().runs} keyed={(r) => r.runId}>
                    {(r) => (
                      <void-row>
                        <void-row-text>
                          <void-button variant="outline" size="sm" data-run-link={r().runId} onClick={() => props.onRun(r().runId)}>
                            {r().displayName || r().runId}
                          </void-button>
                        </void-row-text>
                        <StatusBadge status={runStatus(r().state)} name="run" />
                      </void-row>
                    )}
                  </For>
                </void-rows>
              </void-section>
            </Show>
            <void-section>
              <void-section-head><h2 tabindex="-1">Basics</h2></void-section-head>
              <void-stack gap="inside">
                <void-field label="Project name" required>
                  <void-input name="name" value={draft().name} required ref={listen('void-input', (e: Event) => change({ name: eventValue(e) }))} />
                </void-field>
                <void-field label="Description">
                  <void-input name="description" value={draft().description} ref={listen('void-input', (e: Event) => change({ description: eventValue(e) }))} />
                </void-field>
                <Choice
                  label="Workflow template"
                  name="template"
                  value={draft().templateId}
                  options={o().templates.map((t) => ({ value: t.id, label: t.name || t.key }))}
                  onChange={(templateId) => change({ templateId })}
                />
              </void-stack>
            </void-section>
          </Show>

          <Show when={page() === 'team'}>
            <void-section>
              <void-section-head><h2 tabindex="-1">Team</h2></void-section-head>
              <void-stack gap="inside">
                <Show when={!draft().newTeam}>
                  <Choice
                    label="Team"
                    name="team"
                    value={draft().teamId}
                    options={o().teams.map((t) => ({ value: t.id, label: teamLabel(t) }))}
                    onChange={(teamId) => change({ teamId })}
                  />
                </Show>
                <void-checkbox
                  name="new-team"
                  checked={draft().newTeam}
                  ref={listen('void-change', (e: Event) => change({ newTeam: eventChecked(e) }))}
                >
                  Create a new team
                </void-checkbox>
                <Show when={draft().newTeam}>
                  <void-field label="Team name" required>
                    <void-input name="team-name" value={draft().teamName} required ref={listen('void-input', (e: Event) => change({ teamName: eventValue(e) }))} />
                  </void-field>
                </Show>
                <Choice
                  label="Who can see the channel"
                  name="channel-audience"
                  value={draft().channelAudience}
                  options={AUDIENCES}
                  onChange={(v) => change({ channelAudience: v as Audience })}
                />
              </void-stack>
            </void-section>
            <void-section data-agents>
              <void-section-head><h2>Agents</h2></void-section-head>
              <void-stack gap="inside">
                <Choice
                  label="Lead role"
                  name="lead-role"
                  value={draft().leadRole}
                  options={o().roles.map((r: RoleRecord) => ({ value: r.id, label: r.name }))}
                  onChange={(leadRole) => change({ leadRole })}
                />
                <CaptionedCheckbox
                  label="Assign project lead"
                  caption="Gives the lead agent oversight of this project."
                  name="assign-lead"
                  checked={draft().assignLead}
                  onChange={(assignLead) => change({ assignLead })}
                />
                <CaptionedCheckbox
                  label="Add dev agent"
                  caption="Runs automated worker tasks on the board."
                  name="add-dev"
                  checked={draft().addDev}
                  onChange={(addDev) => change({ addDev })}
                />
                <Show when={draft().addDev}>
                  <Choice
                    label="Dev role"
                    name="dev-role"
                    value={draft().devRole}
                    options={o().roles.map((r: RoleRecord) => ({ value: r.id, label: r.name }))}
                    onChange={(devRole) => change({ devRole })}
                  />
                </Show>
              </void-stack>
            </void-section>
          </Show>

          <Show when={page() === 'repository'}>
            <void-section>
              <void-section-head><h2 tabindex="-1">Repository</h2></void-section-head>
              <void-stack gap="inside">
                <Choice
                  label="Repository source"
                  name="source"
                  value={draft().source}
                  options={SOURCES}
                  onChange={(source) => {
                    setToken('');
                    change({ source: source as RepositorySource, leadPublishes: false });
                  }}
                />
                <Show when={draft().source === 'create'}>
                  <void-field label="GitHub owner" required>
                    <void-input name="owner" placeholder="owner" value={draft().owner} required ref={listen('void-input', (e: Event) => change({ owner: eventValue(e) }))} />
                  </void-field>
                  <Choice
                    label="GitHub visibility"
                    name="visibility"
                    value={draft().visibility}
                    options={VISIBILITIES}
                    onChange={(v) => change({ visibility: v as Draft['visibility'] })}
                  />
                </Show>
                <Show when={draft().source === 'github' || draft().source === 'fork'}>
                  <void-field label="GitHub repository" required>
                    <void-input
                      name="repository"
                      placeholder="owner/repo"
                      value={draft().repository}
                      required
                      ref={listen('void-input', (e: Event) => change({ repository: eventValue(e) }))}
                    />
                  </void-field>
                </Show>
                <Show when={draft().source === 'fork'}>
                  <void-field label="Fork repository" required>
                    <void-input name="fork" placeholder="your-user/repo" value={draft().fork} required ref={listen('void-input', (e: Event) => change({ fork: eventValue(e) }))} />
                  </void-field>
                  <void-field label="Upstream branch">
                    <void-input
                      name="upstream-branch"
                      placeholder="main"
                      value={draft().upstreamBranch}
                      ref={listen('void-input', (e: Event) => change({ upstreamBranch: eventValue(e) }))}
                    />
                  </void-field>
                </Show>
                <Show when={onGitHub(draft())}>
                  {/* A fork is only there to open pull requests from, so that can't be switched off. */}
                  <CaptionedCheckbox
                    label="Publish pull requests to GitHub"
                    caption="Lets Workflows open pull requests on GitHub using your Assets grant."
                    name="publish"
                    checked={publishes(draft())}
                    disabled={draft().source === 'fork'}
                    onChange={(publish) => change({ publish })}
                  />
                  <Show when={consentAllowed(draft())}>
                    <void-checkbox
                      name="lead-publishes"
                      checked={draft().leadPublishes}
                      ref={listen('void-change', (e: Event) => change({ leadPublishes: eventChecked(e) }))}
                    >
                      Let the lead agent publish without asking each time
                    </void-checkbox>
                  </Show>
                  <TokenField token={token()} required={needsToken(draft())} onToken={changeToken} />
                  <Show when={granted()}>
                    <void-actions>
                      <void-button variant="outline" color="error" data-action="revoke-grant" disabled={working() !== ''} onClick={() => void revoke()}>
                        Revoke grant
                      </void-button>
                    </void-actions>
                  </Show>
                </Show>
                <Show when={draft().source !== 'none'}>
                  <Choice
                    label="Who can see the repository"
                    name="repository-audience"
                    value={draft().repositoryAudience}
                    options={REPOSITORY_AUDIENCES}
                    onChange={(v) => change({ repositoryAudience: v as RepositoryAudience })}
                  />
                  <Choice
                    label="Who can merge"
                    name="merge"
                    value={mergeOf(draft())}
                    options={MERGES.map((m) => ({ ...m, disabled: !mergeAllowed(draft(), m.value) }))}
                    onChange={(v) => change({ merge: v as Merge })}
                  />
                </Show>
              </void-stack>
            </void-section>
          </Show>

          <Show when={page() === 'review' && planned()}>
            {(p) => (
              <Review
                plan={p().plan}
                exposes={p().exposes}
                allowed={allowed()}
                onAllow={(what, on) => setAllowed((all) => (on ? [...all.filter((e) => e !== what), what] : all.filter((e) => e !== what)))}
                draft={draft()}
                team={o().teams.find((t) => t.id === draft().teamId)}
                template={o().templates.find((t) => t.id === draft().templateId)?.name ?? ''}
                role={(id) => o().roles.find((r) => r.id === id)?.name ?? ''}
              />
            )}
          </Show>

          <Show when={failure()}>
            {(f) => (
              <>
                <void-banner color="error" role="alert" data-error="setup">
                  <void-banner-title>{f().label}</void-banner-title>
                  <void-banner-description>{f().detail}</void-banner-description>
                </void-banner>
                <void-actions>
                  <void-button variant="outline" disabled={page() === 'review' && !stale() && !startable()} onClick={tryAgain}>Try again</void-button>
                </void-actions>
              </>
            )}
          </Show>

          <void-actions>
            <void-button variant="outline" onClick={back}>Back</void-button>
            <Show
              when={page() === 'review'}
              fallback={
                <void-button variant="filled" disabled={!ready() || working() !== ''} onClick={next}>
                  {working() === 'plan' ? 'Planning…' : 'Next'}
                </void-button>
              }
            >
              <void-button
                variant="filled"
                disabled={working() !== '' || !startable()}
                onClick={() => void start()}
              >
                {working() === 'start' ? 'Starting…' : working() === 'plan' ? 'Planning…' : 'Create project'}
              </void-button>
            </Show>
          </void-actions>
        </void-stack>
      )}
    </Show>
  );
}

interface ChoiceProps {
  label: string;
  name: string;
  value: string;
  options: { value: string; label: string; disabled?: boolean }[];
  onChange: (value: string) => void;
}

function Choice(props: ChoiceProps) {
  return (
    <void-field label={props.label} required>
      <void-select>
        <select name={props.name} aria-label={props.label} onChange={(e: Event) => props.onChange((e.target as HTMLSelectElement).value)}>
          {/* Nothing is chosen yet: never show the first entry as if it were. */}
          <Show when={!props.options.some((o) => o.value === props.value)}>
            <option value="" selected></option>
          </Show>
          <For each={props.options} keyed={(o) => o.value}>
            {(o) => <option value={o().value} selected={o().value === props.value} disabled={o().disabled}>{o().label}</option>}
          </For>
        </select>
      </void-select>
    </void-field>
  );
}

interface ReviewProps {
  plan: PlanProjectResponse;
  exposes: Exposure[];
  allowed: Exposure[];
  onAllow: (what: Exposure, on: boolean) => void;
  draft: Draft;
  team?: TeamRecord;
  template: string;
  role: (id: string) => string;
}

function Review(props: ReviewProps) {
  const target = () => props.plan.choices?.repository?.publicationTarget;
  const facts = (): [string, string][] => {
    const d = props.draft;
    const slug = slugify(d.name);
    const out: [string, string][] = [
      ['Project name', d.name.trim()],
      ['Workflow template', props.template],
      ['Team', props.team ? teamLabel(props.team) : d.teamId],
      ['Who can see the channel', labelOf(AUDIENCES, d.channelAudience)],
      ['Lead role', props.role(d.leadRole)],
    ];
    if (d.assignLead) out.push(['Assign project lead', `${slug}-lead`]);
    if (d.addDev) out.push(['Dev role', props.role(d.devRole)]);
    out.push(['Repository source', labelOf(SOURCES, d.source)]);
    if (d.source === 'none') return out;
    const t = target();
    if (d.source === 'create') out.push(['GitHub repository', `${d.owner.trim()}/${slug}`]);
    else if (onGitHub(d)) out.push(['GitHub repository', githubURL(d.repository) ?? '']);
    if (d.source === 'fork') out.push(['Fork repository', githubURL(d.fork) ?? '']);
    if (t && d.source === 'fork') out.push(['Upstream branch', t.upstreamBaseRef]);
    // What Combine found out about an existing repository: who sees what is published there.
    const visibility = d.source === 'create' ? d.visibility : t?.visibility;
    if (visibility) out.push(['GitHub visibility', labelOf(VISIBILITIES, visibility)]);
    out.push(['Who can see the repository', labelOf(AUDIENCES, d.repositoryAudience)], ['Who can merge', labelOf(MERGES, mergeOf(d))]);
    if (standingConsent(d)) out.push(['Let the lead agent publish without asking each time', `${slug}-lead`]);
    return out;
  };
  return (
    <void-section data-review>
      <void-section-head>
        <h2 tabindex="-1">Review</h2>
        <p>Check the plan below before starting.</p>
      </void-section-head>
      <void-stack>
        <For each={props.plan.blockedReasons}>
          {(b) => (
            <void-banner color="error" role="alert">
              <void-banner-description>{b.message}</void-banner-description>
            </void-banner>
          )}
        </For>
        <void-rows>
          <For each={facts()} keyed={(f) => f[0]}>
            {(f) => (
              <void-row>
                <void-row-text>
                  <span data-void-type="caption">{f()[0]}</span>
                  <span>{f()[1]}</span>
                </void-row-text>
              </void-row>
            )}
          </For>
          <Show when={target()}>
            {(t) => (
              <void-row data-publishing>
                <void-row-text>
                  <span data-void-type="caption">Publish pull requests to GitHub</span>
                  <span>{[t().upstreamName, t().publishingAccountLogin && `@${t().publishingAccountLogin}`].filter(Boolean).join(' · ')}</span>
                  <Show when={cannotPublish(props.plan)}>
                    <span data-void-type="caption" role="alert">This GitHub account cannot push to that repository.</span>
                  </Show>
                </void-row-text>
                <Show when={cannotPublish(props.plan)}>
                  <void-badge size="sm" color="error">Failed</void-badge>
                </Show>
              </void-row>
            )}
          </Show>
        </void-rows>
        <void-rows data-components>
          <For each={props.plan.components} keyed={(c) => c.componentId}>
            {(c) => (
              <void-row data-component={c().componentId}>
                <void-row-text>
                  <span>{c().name}</span>
                  <span data-void-type="caption">
                    {[c().kind.replaceAll('_', ' '), audienceText(c().audience)].filter(Boolean).join(' · ')}
                  </span>
                  <Show when={c().manualAction}><span data-void-type="caption">{c().manualAction}</span></Show>
                  <For each={[...c().conflicts, ...c().blockedReasons]}>
                    {(b) => <span data-void-type="caption" role="alert">{b.message}</span>}
                  </For>
                </void-row-text>
                <Show when={c().availability !== ComponentAvailability.AVAILABLE}>
                  <void-badge size="sm" color="error">Failed</void-badge>
                </Show>
              </void-row>
            )}
          </For>
        </void-rows>
        <For each={props.exposes}>
          {(what) => (
            <void-checkbox
              name={`allow-${what}`}
              checked={props.allowed.includes(what)}
              ref={listen('void-change', (e: Event) => props.onAllow(what, eventChecked(e)))}
            >
              {EXPOSURES[what]}
            </void-checkbox>
          )}
        </For>
      </void-stack>
    </void-section>
  );
}
