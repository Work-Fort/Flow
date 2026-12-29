// SPDX-License-Identifier: Apache-2.0
// `/flow/projects/new`: set up a team, board, repository and channel, or come
// back to a setup that isn't finished (`?run=<id>`).
import { createSignal, flush, For, onCleanup, Show } from 'solid-js';
import { ComponentAvailability, ProvisioningErrorCode, type PlanProjectResponse, type RoleRecord, type TeamRecord } from '@workfort/proto';
import { timestampMs } from '@bufbuild/protobuf/wkt';
import { useBusy } from '../lib/busy';
import { eventChecked, eventValue, listen } from '../lib/events';
import { ImportAccess } from '../lib/import-access';
import {
  audienceText,
  basicsReady,
  choicesFor,
  emptyDraft,
  githubURL,
  repositoryReady,
  runStatus,
  teamReady,
  type Draft,
  type RepositorySource,
} from '../lib/project-setup';
import { createResource } from '../lib/resource';
import { createProvisioningAPI, failureText, newKey, ProvisioningFailure, type ProvisioningAPI } from '../stores/provisioning';
import { ProjectRun } from './project-run';
import { StatusBadge, TokenField } from './project-setup-parts';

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
];

const teamLabel = (t: TeamRecord) => t.displayName || t.name || t.slug;
/** A first suggestion, which the person sees and can change. */
const suggest = <T extends { id: string }>(list: T[], fits: (entry: T) => boolean) => list.find(fits)?.id ?? '';

type Page = 'basics' | 'team' | 'repository' | 'review';
const PAGES: Page[] = ['basics', 'team', 'repository', 'review'];

interface Failure {
  label: 'Could not build project plan.' | 'Could not start project setup.';
  detail: string;
}

function Setup(props: { api: ProvisioningAPI; onRun: (runId: string) => void; onBack: () => void }) {
  const { api } = props;
  const access = new ImportAccess(api);
  const aborter = new AbortController();
  const [draft, setDraft] = createSignal<Draft>(emptyDraft());
  // Only in memory, and only until the setup starts or the wizard closes.
  const [token, setToken] = createSignal('');
  const [edited, setEdited] = createSignal(false);
  const [page, setPage] = createSignal<Page>('basics');
  const [working, setWorking] = createSignal<'' | 'plan' | 'start'>('');
  const [failure, setFailure] = createSignal<Failure | null>(null);
  // `key` stays the same when the start of this plan is sent again.
  const [planned, setPlanned] = createSignal<{ plan: PlanProjectResponse; key: string } | null>(null);
  // Flow won't start this plan any more: it needs a new one.
  const [stale, setStale] = createSignal(false);
  let root: HTMLElement | undefined;
  let askedTeam = { name: '', key: '' };

  onCleanup(() => {
    aborter.abort();
    access.abandon();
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
    }));
    return { templates, roles, teams, runs };
  });

  function change(part: Partial<Draft>) {
    setDraft((d) => ({ ...d, ...part }));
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
    const check = { basics: basicsReady, team: teamReady, repository: repositoryReady, review: () => false }[page()];
    return check(draft());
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

  async function work(what: 'plan' | 'start', label: Failure['label'], call: () => Promise<void>) {
    if (working()) return;
    setWorking(what);
    setFailure(null);
    try {
      await call();
    } catch (e) {
      setFailure({ label, detail: failureText(e) });
    } finally {
      setWorking('');
      // The wizard closed meanwhile: withdraw what was made for it.
      if (aborter.signal.aborted) access.abandon();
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
    work('plan', 'Could not build project plan.', async () => {
      const d = draft();
      const secret = token().trim();
      const teamId = await ensureTeam(d);
      const sourceUrl = d.source === 'github' ? githubURL(d.repository) : null;
      const importRef = await access.ensure(sourceUrl && secret ? { sourceUrl, teamId, token: secret } : null);
      const answer = await api.planProject(choicesFor(d, teamId, importRef));
      if (aborter.signal.aborted) return;
      setPlanned({ plan: answer, key: newKey() });
      setStale(false);
      goTo('review');
    });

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
        access.started();
        setToken('');
        setEdited(false);
        if (!aborter.signal.aborted) props.onRun(run.runId);
      } catch (e) {
        const { PLAN_EXPIRED, PLAN_CONSUMED, CONFIRMATION_REQUIRED } = ProvisioningErrorCode;
        // It may have started although the answer got lost: then the setup uses the reference.
        if (!(e instanceof ProvisioningFailure) || e.status === 0 || e.status >= 500) access.started();
        if (e instanceof ProvisioningFailure && [PLAN_EXPIRED, PLAN_CONSUMED, CONFIRMATION_REQUIRED].includes(e.code)) setStale(true);
        throw e;
      }
    });

  const tryAgain = () => void (page() === 'review' && !stale() ? start() : plan());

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
                          <void-button variant="ghost" size="sm" data-run-link={r().runId} onClick={() => props.onRun(r().runId)}>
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
                  label="Lead role"
                  name="lead-role"
                  value={draft().leadRole}
                  options={o().roles.map((r: RoleRecord) => ({ value: r.id, label: r.name }))}
                  onChange={(leadRole) => change({ leadRole })}
                />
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
                    change({ source: source as RepositorySource });
                  }}
                />
                <Show when={draft().source === 'github'}>
                  <void-field label="GitHub repository" required>
                    <void-input
                      name="repository"
                      placeholder="owner/repo"
                      value={draft().repository}
                      required
                      ref={listen('void-input', (e: Event) => change({ repository: eventValue(e) }))}
                    />
                  </void-field>
                  <TokenField token={token()} onToken={(value) => { setToken(value); setEdited(true); setFailure(null); }} />
                </Show>
                <Show when={draft().source !== 'none'}>
                  <void-checkbox
                    name="keep-private"
                    checked={draft().keepPrivate}
                    ref={listen('void-change', (e: Event) => change({ keepPrivate: eventChecked(e) }))}
                  >
                    Keep private
                  </void-checkbox>
                </Show>
              </void-stack>
            </void-section>
          </Show>

          <Show when={page() === 'review' && planned()}>
            {(p) => (
              <Review
                plan={p().plan}
                draft={draft()}
                team={o().teams.find((t) => t.id === draft().teamId)}
                template={o().templates.find((t) => t.id === draft().templateId)?.name ?? ''}
                role={o().roles.find((r) => r.id === draft().leadRole)?.name ?? ''}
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
                  <void-button variant="outline" onClick={tryAgain}>Try again</void-button>
                </void-actions>
              </>
            )}
          </Show>

          <void-actions>
            <void-button variant="ghost" onClick={back}>Back</void-button>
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
                disabled={working() !== '' || stale() || !planned()?.plan.canStart}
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
  options: { value: string; label: string }[];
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
            {(o) => <option value={o().value} selected={o().value === props.value}>{o().label}</option>}
          </For>
        </select>
      </void-select>
    </void-field>
  );
}

function Review(props: { plan: PlanProjectResponse; draft: Draft; team?: TeamRecord; template: string; role: string }) {
  const facts = (): [string, string][] => {
    const d = props.draft;
    return [
      ['Project name', d.name.trim()],
      ['Team', props.team ? teamLabel(props.team) : d.teamId],
      ['Workflow template', props.template],
      ['Lead role', props.role],
      ['Repository source', SOURCES.find((s) => s.value === d.source)!.label],
      ...(d.source === 'github' ? [['GitHub repository', githubURL(d.repository) ?? ''] as [string, string]] : []),
    ];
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
      </void-stack>
    </void-section>
  );
}
