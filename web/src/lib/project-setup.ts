// SPDX-License-Identifier: Apache-2.0
// What the person chose for a new project, and how its setup goes on. No requests here.
import type { MessageInitShape } from '@bufbuild/protobuf';
import {
  AudienceScope,
  MergePolicy,
  ProvisioningRunState,
  ProvisioningStepState,
  PublicationApprovalMode,
  type EffectiveAudience,
  type PlanProjectRequestSchema,
  type ProjectProvisioningProgressEvent,
  type ProjectProvisioningRun,
  type ProvisionedResource,
} from '@workfort/proto';

export type RepositorySource = 'none' | 'empty' | 'github';

export interface Draft {
  name: string;
  description: string;
  templateId: string;
  teamId: string;
  newTeam: boolean;
  teamName: string;
  leadRole: string;
  source: RepositorySource;
  /** As typed; see {@link githubURL}. */
  repository: string;
  /** Only the team sees the repository. Otherwise everyone in the fort. */
  keepPrivate: boolean;
}

export const emptyDraft = (): Draft => ({
  name: '',
  description: '',
  templateId: '',
  teamId: '',
  newTeam: false,
  teamName: '',
  leadRole: '',
  source: 'empty',
  repository: '',
  keepPrivate: true,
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

export const basicsReady = (d: Draft) => slugify(d.name) !== '' && d.templateId !== '';
export const teamReady = (d: Draft) => (d.newTeam ? d.teamName.trim() !== '' : d.teamId !== '') && d.leadRole !== '';
export const repositoryReady = (d: Draft) => d.source !== 'github' || githubURL(d.repository) !== null;

type Choices = NonNullable<MessageInitShape<typeof PlanProjectRequestSchema>['choices']>;

/** The request for a plan. `importRef` stands for a repository that Combine read with the person's token. */
export function choicesFor(d: Draft, teamId: string, importRef: string): Choices {
  const slug = slugify(d.name);
  const name = d.name.trim();
  const source = (): NonNullable<Choices['repository']>['source'] => {
    if (d.source === 'empty') return { case: 'empty', value: {} };
    return importRef ? { case: 'importRef', value: importRef } : { case: 'publicUrl', value: githubURL(d.repository) ?? '' };
  };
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
            audience: d.keepPrivate ? AudienceScope.TEAM : AudienceScope.FORT,
            // The wizard asks for neither publishing nor merging by agents, so it allows neither.
            mergePolicy: MergePolicy.HUMAN_ONLY,
            publicationApprovalMode: PublicationApprovalMode.HUMAN_EACH_CHANGE,
          },
        }),
    channel: { name: slug, handle: slug, audience: AudienceScope.TEAM },
    board: { name, templateId: d.templateId },
    agents: [{ agentId: `${slug}-lead`, name: `${slug}-lead`, roleId: d.leadRole }],
  };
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
const DONE: Status = { text: 'Done', color: 'success' };
const FAILED: Status = { text: 'Failed', color: 'error' };
const CANCELLED: Status = { text: 'Cancelled', color: 'default' };

const RUN: Partial<Record<ProvisioningRunState, Status>> = {
  [ProvisioningRunState.PENDING]: STARTING,
  [ProvisioningRunState.RUNNING]: RUNNING,
  [ProvisioningRunState.WAITING_FOR_USER]: WAITING,
  // A step failed and the others are done. It goes on after a retry.
  [ProvisioningRunState.PARTIAL]: FAILED,
  [ProvisioningRunState.CANCEL_REQUESTED]: RUNNING,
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
