// SPDX-License-Identifier: Apache-2.0
// What the person chose for a new project, and how its setup goes on. No requests here.
import type { MessageInitShape } from '@bufbuild/protobuf';
import {
  AudienceScope,
  ForgeGrantAction,
  ForgeGrantEligibility,
  MergePolicy,
  ProvisioningRunState,
  ProvisioningStepState,
  PublicationApprovalMode,
  RepoVisibility,
  type CreateForgeGrantRequestSchema,
  type CreateImportSourceResponse,
  type EffectiveAudience,
  type ForgeGrant,
  type PlanProjectRequestSchema,
  type PlanProjectResponse,
  type ProjectProvisioningProgressEvent,
  type ProjectProvisioningRun,
  type ProvisionedResource,
  type PublicationTarget,
} from '@workfort/proto';

export type RepositorySource = 'none' | 'empty' | 'github' | 'fork' | 'create';
export type Audience = 'members' | 'team' | 'fort';
/** Combine can't limit a repository to named members. */
export type RepositoryAudience = Exclude<Audience, 'members'>;
export type Merge = 'human' | 'lead' | 'upstream';

export interface Draft {
  name: string;
  description: string;
  templateId: string;
  teamId: string;
  newTeam: boolean;
  teamName: string;
  channelAudience: Audience;
  leadRole: string;
  /** Hive's explicit assignment. The role alone never stands for it. */
  assignLead: boolean;
  addDev: boolean;
  devRole: string;
  source: RepositorySource;
  /** `github`: what is imported. `fork`: the upstream. As typed; see {@link githubURL}. */
  repository: string;
  /** `fork`: where branches are pushed. As typed. */
  fork: string;
  /** `fork`: empty for the upstream's default branch. */
  upstreamBranch: string;
  /** `create` */
  owner: string;
  visibility: 'private' | 'public';
  /** `github` and `create`. A fork is always published from; see {@link publishes}. */
  publish: boolean;
  /** As ticked; see {@link standingConsent}. */
  leadPublishes: boolean;
  repositoryAudience: RepositoryAudience;
  /** As chosen; see {@link mergeOf}. */
  merge: Merge;
}

export const emptyDraft = (): Draft => ({
  name: '',
  description: '',
  templateId: '',
  teamId: '',
  newTeam: false,
  teamName: '',
  channelAudience: 'team',
  leadRole: '',
  assignLead: false,
  addDev: true,
  devRole: '',
  source: 'empty',
  repository: '',
  fork: '',
  upstreamBranch: '',
  owner: '',
  visibility: 'private',
  publish: false,
  leadPublishes: false,
  repositoryAudience: 'team',
  merge: 'human',
});

/** The project's name for the repository, the channel, its handle and the Lead agent. */
export const slugify = (name: string) =>
  name
    .normalize('NFKD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .slice(0, 64)
    .replace(/^-+|-+$/g, '');

/**
 * The address of a GitHub repository written as `owner/repo` or as its URL.
 * Null for anything else, such as an address with a token in it: a public
 * address goes to Flow, which must never get one.
 */
export function githubURL(typed: string): string | null {
  const match = /^(?:https:\/\/github\.com\/)?([A-Za-z0-9][A-Za-z0-9-]*)\/([A-Za-z0-9._-]+?)(?:\.git)?\/?$/.exec(typed.trim());
  if (!match || match[2] === '.' || match[2] === '..') return null;
  return `https://github.com/${match[1]}/${match[2]}`;
}

const OWNER = /^[A-Za-z0-9][A-Za-z0-9-]*$/;

/** The source is on GitHub, so that pull requests can be opened there. */
export const onGitHub = (d: Draft) => d.source === 'github' || d.source === 'fork' || d.source === 'create';
export const publishes = (d: Draft) => d.source === 'fork' || (onGitHub(d) && d.publish);
/** Standing consent can be given: something is published, and the project has a Lead to do it. */
export const consentAllowed = (d: Draft) => publishes(d) && d.assignLead;
/** The Lead publishes what it reviewed, without a person approving each change. */
export const standingConsent = (d: Draft) => consentAllowed(d) && d.leadPublishes;
/** Combine can't do it without the person's token. Only a public repository can be read without one. */
export const needsToken = (d: Draft) => d.source === 'fork' || d.source === 'create' || publishes(d);

/** Who can be chosen to merge: nobody here for a fork, and a Lead only where the project has one. */
export const mergeAllowed = (d: Draft, merge: Merge) =>
  d.source === 'fork' ? merge === 'upstream' : merge === 'human' || (merge === 'lead' && d.assignLead);
/** Who merges. A choice that no longer fits the others gives way to the strictest one. */
export const mergeOf = (d: Draft): Merge => (d.source === 'fork' ? 'upstream' : mergeAllowed(d, d.merge) ? d.merge : 'human');

export const basicsReady = (d: Draft) => slugify(d.name) !== '' && d.templateId !== '';
export const teamReady = (d: Draft) =>
  (d.newTeam ? d.teamName.trim() !== '' : d.teamId !== '') && d.leadRole !== '' && (!d.addDev || d.devRole !== '');
export function repositoryReady(d: Draft, hasToken: boolean): boolean {
  if (needsToken(d) && !hasToken) return false;
  switch (d.source) {
    case 'github':
      return githubURL(d.repository) !== null;
    case 'fork': {
      const [upstream, fork] = [githubURL(d.repository), githubURL(d.fork)];
      return upstream !== null && fork !== null && upstream.toLowerCase() !== fork.toLowerCase();
    }
    case 'create':
      return OWNER.test(d.owner.trim());
    default:
      return true;
  }
}

/** What Combine is asked to allow. The token is added where it is sent. */
export type GrantRequest = Omit<MessageInitShape<typeof CreateForgeGrantRequestSchema>, '$typeName' | '$unknown' | 'token' | 'idempotencyKey'>;

/** The access that the choices need, and no more. Null when they need none. */
export function grantFor(d: Draft, teamId: string): GrantRequest | null {
  // A Lead that publishes or merges by itself uses the grant too.
  const leads = standingConsent(d) || (publishes(d) && mergeOf(d) === 'lead');
  const userEligibility = leads ? ForgeGrantEligibility.PROJECT_LEADS : ForgeGrantEligibility.OWNER_ONLY;
  const { SYNC, PUSH_BRANCH, OPEN_PULL_REQUEST, MERGE, CREATE_REPOSITORY } = ForgeGrantAction;
  if (d.source === 'fork') {
    return {
      teamId,
      target: { case: 'fork', value: { upstreamUrl: githubURL(d.repository) ?? '', forkUrl: githubURL(d.fork) ?? '' } },
      allowedActions: [SYNC, PUSH_BRANCH, OPEN_PULL_REQUEST],
      userEligibility,
    };
  }
  const write = publishes(d) ? [PUSH_BRANCH, OPEN_PULL_REQUEST, MERGE] : [];
  if (d.source === 'create') {
    return {
      teamId,
      target: {
        case: 'newRepository',
        value: {
          forgeUrl: 'https://github.com',
          namespace: d.owner.trim(),
          name: slugify(d.name),
          visibility: d.visibility === 'public' ? RepoVisibility.PUBLIC : RepoVisibility.PRIVATE,
        },
      },
      allowedActions: [CREATE_REPOSITORY, SYNC, ...write],
      userEligibility,
    };
  }
  if (!publishes(d)) return null;
  return { teamId, target: { case: 'repositoryUrl', value: githubURL(d.repository) ?? '' }, allowedActions: [SYNC, ...write], userEligibility };
}

const VISIBILITY: Partial<Record<RepoVisibility, string>> = {
  [RepoVisibility.PRIVATE]: 'private',
  [RepoVisibility.INTERNAL]: 'internal',
  [RepoVisibility.PUBLIC]: 'public',
};
const visibilityName = (v: RepoVisibility) => VISIBILITY[v] ?? '';

/** Where pull requests go, as Combine verified it. */
function targetFor(d: Draft, grant: ForgeGrant | undefined): Omit<PublicationTarget, '$typeName' | '$unknown'> | undefined {
  const t = grant?.target;
  if (!grant || !t || !publishes(d)) return undefined;
  const fork = d.source === 'fork';
  return {
    provider: t.provider,
    // Empty for a repository that the setup creates.
    upstreamRepoId: fork ? t.upstreamRepoId : t.forgeRepoId,
    forkRepoId: fork ? t.forgeRepoId : '',
    forkVerified: fork && t.forkVerified,
    upstreamBaseRef: (fork && d.upstreamBranch.trim()) || t.defaultBranch || 'main',
    publishingAccountId: grant.accountId,
    publishingAccountLogin: grant.accountLogin,
    visibility: visibilityName(fork ? t.upstreamVisibility : t.visibility),
    upstreamName: fork ? t.upstreamName : t.name,
    forkName: fork ? t.name : '',
    forkVisibility: fork ? visibilityName(t.visibility) : '',
  };
}

/** What Combine gave for the choices. Neither has a token in it. */
export interface Access {
  /** Stands for a repository that Combine read with the person's token. */
  source?: CreateImportSourceResponse;
  grant?: ForgeGrant;
}

type Choices = NonNullable<MessageInitShape<typeof PlanProjectRequestSchema>['choices']>;

const AUDIENCE = { members: AudienceScope.MEMBERS, team: AudienceScope.TEAM, fort: AudienceScope.FORT } as const;
const MERGE = { human: MergePolicy.HUMAN_ONLY, lead: MergePolicy.LEAD_APPROVES, upstream: MergePolicy.UPSTREAM_ONLY } as const;

/** The request for a plan. */
export function choicesFor(d: Draft, teamId: string, access: Access): Choices {
  const slug = slugify(d.name);
  const name = d.name.trim();
  const source = (): NonNullable<Choices['repository']>['source'] => {
    if (d.source === 'empty') return { case: 'empty', value: {} };
    if (d.source === 'create') return { case: 'empty', value: { upstream: `${d.owner.trim()}/${slug}` } };
    return access.source ? { case: 'importRef', value: access.source.importRef } : { case: 'publicUrl', value: githubURL(d.repository) ?? '' };
  };
  const agents = [
    { agentId: `${slug}-lead`, name: `${slug}-lead`, roleId: d.leadRole, isProjectLead: d.assignLead },
    ...(d.addDev ? [{ agentId: `${slug}-dev`, name: `${slug}-dev`, roleId: d.devRole }] : []),
  ];
  return {
    teamId,
    displayName: name,
    slug,
    description: d.description.trim(),
    ...(d.source === 'none'
      ? {}
      : {
          repository: {
            name: slug,
            source: source(),
            audience: AUDIENCE[d.repositoryAudience],
            mergePolicy: MERGE[mergeOf(d)],
            publicationTarget: targetFor(d, access.grant),
            publicationApprovalMode: standingConsent(d) ? PublicationApprovalMode.LEAD_REVIEWED : PublicationApprovalMode.HUMAN_EACH_CHANGE,
            forgeGrantId: access.grant?.grantId ?? '',
          },
        }),
    channel: {
      name: slug,
      handle: slug,
      audience: AUDIENCE[d.channelAudience],
      // The person is always a member.
      members: d.channelAudience === 'members' ? agents.map((a) => a.agentId) : [],
    },
    board: { name, templateId: d.templateId },
    agents,
  };
}

/** Pull requests are wanted, but the account can't write there. Flow doesn't block such a plan. */
export function cannotPublish(plan: PlanProjectResponse): boolean {
  const repository = plan.components.find((c) => c.kind === 'repository');
  // A repository that the setup creates has no ID yet, so nobody can write to it now.
  return !!plan.choices?.repository?.publicationTarget?.upstreamRepoId && !!repository && !repository.canPublish;
}

export type Exposure = 'fort' | 'public';

/** What more people will see than now. The person has to allow each of them before the start. */
export function exposures(plan: PlanProjectResponse, source: CreateImportSourceResponse | undefined): Exposure[] {
  const repository = plan.choices?.repository;
  const out: Exposure[] = [];
  // Anything that Combine didn't find to be public counts as private.
  if (source && source.source?.visibility !== RepoVisibility.PUBLIC && repository?.audience === AudienceScope.FORT) out.push('fort');
  const t = repository?.publicationTarget;
  // The branches of a pull request are in the fork. An unknown visibility may be public.
  const open = (visibility: string) => visibility === 'public' || visibility === '';
  if (t && (open(t.visibility) || (t.forkRepoId !== '' && open(t.forkVisibility)))) out.push('public');
  return out;
}

const SCOPE: Partial<Record<AudienceScope, string>> = {
  [AudienceScope.MEMBERS]: 'members',
  [AudienceScope.TEAM]: 'team',
  [AudienceScope.FORT]: 'fort',
  [AudienceScope.PUBLIC]: 'public',
};
/** Who can see something: the service's own words, or else the scope's name in the contract. */
export const audienceText = (a: EffectiveAudience | undefined): string => a?.summary || (a && SCOPE[a.scope]) || '';

// --- A run ---

export interface Status {
  text: string;
  color: 'default' | 'success' | 'info' | 'warning' | 'error';
}

const STARTING: Status = { text: 'Starting…', color: 'info' };
const RUNNING: Status = { text: 'Running', color: 'info' };
const WAITING: Status = { text: 'Waiting for confirmation', color: 'warning' };
export const CANCELLING: Status = { text: 'Cancelling…', color: 'info' };
const DONE: Status = { text: 'Done', color: 'success' };
const FAILED: Status = { text: 'Failed', color: 'error' };
const CANCELLED: Status = { text: 'Cancelled', color: 'default' };

const RUN: Partial<Record<ProvisioningRunState, Status>> = {
  [ProvisioningRunState.PENDING]: STARTING,
  [ProvisioningRunState.RUNNING]: RUNNING,
  [ProvisioningRunState.WAITING_FOR_USER]: WAITING,
  // A step failed and the others are done. It goes on after a retry.
  [ProvisioningRunState.PARTIAL]: FAILED,
  [ProvisioningRunState.CANCEL_REQUESTED]: CANCELLING,
  [ProvisioningRunState.SUCCEEDED]: DONE,
  [ProvisioningRunState.FAILED]: FAILED,
  [ProvisioningRunState.CANCELLED]: CANCELLED,
};
export const runStatus = (s: ProvisioningRunState): Status | undefined => RUN[s];

const STEP: Partial<Record<ProvisioningStepState, Status>> = {
  [ProvisioningStepState.RUNNING]: RUNNING,
  // Flow is finding out what happened.
  [ProvisioningStepState.UNKNOWN_OUTCOME]: RUNNING,
  [ProvisioningStepState.WAITING_FOR_USER]: WAITING,
  [ProvisioningStepState.SUCCEEDED]: DONE,
  [ProvisioningStepState.FAILED_RETRYABLE]: FAILED,
  [ProvisioningStepState.FAILED_PERMANENT]: FAILED,
  [ProvisioningStepState.CANCELLED]: CANCELLED,
};
/** Undefined for a step that hasn't started. */
export const stepStatus = (s: ProvisioningStepState): Status | undefined => STEP[s];

export const isFinal = (run: ProjectProvisioningRun) =>
  [ProvisioningRunState.SUCCEEDED, ProvisioningRunState.FAILED, ProvisioningRunState.CANCELLED].includes(run.state);

/** The run still takes a retry, a confirmation or a cancel. */
export const isOpen = (run: ProjectProvisioningRun) => !isFinal(run) && run.state !== ProvisioningRunState.CANCEL_REQUESTED;

/** The newer of two readings of one run: an answer can arrive after a later event. */
export const newerRun = (now: ProjectProvisioningRun | undefined, next: ProjectProvisioningRun): ProjectProvisioningRun =>
  now && now.eventVersion > next.eventVersion ? now : next;

/** The run after an event; `missed` when one before it is missing, so the run has to be read again. */
export function applyEvent(run: ProjectProvisioningRun, e: ProjectProvisioningProgressEvent): ProjectProvisioningRun | 'missed' {
  if (e.runId !== run.runId || e.eventVersion <= run.eventVersion) return run;
  if (e.eventVersion > run.eventVersion + 1n || e.changedSteps.some((s) => !run.steps.some((r) => r.stepId === s.stepId))) return 'missed';
  return {
    ...run,
    state: e.state,
    steps: run.steps.map((s) => e.changedSteps.find((c) => c.stepId === s.stepId) ?? s),
    retained: e.retained,
    waitingReason: e.waitingReason,
    eventVersion: e.eventVersion,
    updatedAt: e.occurredAt ?? run.updatedAt,
  };
}

export type CompletionLink =
  | { kind: 'board'; label: 'Open board'; instanceId: string }
  | { kind: 'repository'; label: 'Open repository'; path: string }
  | { kind: 'channel'; label: 'Open channel'; path: string };

/**
 * What the run made and the person can open. Paths are within the fort and
 * built from IDs: the services' own links are for outside the shell.
 */
export function completionLinks(run: ProjectProvisioningRun): CompletionLink[] {
  // A cancelled setup may have removed them again.
  if (run.state === ProvisioningRunState.CANCELLED) return [];
  const made = run.steps.flatMap((s) => s.resources);
  const find = (service: string, kind: string): ProvisionedResource | undefined => made.find((r) => r.service === service && r.kind === kind);
  const [board, repository, channel] = [find('flow', 'board'), find('combine', 'repository'), find('sharkfin', 'channel')];
  const out: CompletionLink[] = [];
  if (board) out.push({ kind: 'board', label: 'Open board', instanceId: board.id });
  if (repository) {
    out.push({ kind: 'repository', label: 'Open repository', path: `/combine/repos/${repository.name.split('/').map(encodeURIComponent).join('/')}` });
  }
  if (channel) out.push({ kind: 'channel', label: 'Open channel', path: `/chat?channel=${encodeURIComponent(channel.id)}` });
  return out;
}
