// SPDX-License-Identifier: Apache-2.0
// Flow, Hive and Combine as far as setting up a project needs them. Requests
// and answers go through the Proto types, so a field that isn't in the
// contract fails here.
import { create, type DescMessage, type MessageInitShape } from '@bufbuild/protobuf';
import { timestampFromMs } from '@bufbuild/protobuf/wkt';
import {
  AudienceScope,
  CancelProjectProvisioningRequestSchema,
  CancelProjectProvisioningResponseSchema,
  ComponentAvailability,
  ConfirmProjectStepRequestSchema,
  ConfirmProjectStepResponseSchema,
  CreateForgeGrantRequestSchema,
  CreateForgeGrantResponseSchema,
  CreateImportSourceRequestSchema,
  CreateImportSourceResponseSchema,
  ForgeGrantState,
  fromWireJson,
  GetProjectProvisioningResponseSchema,
  ListProjectProvisioningsResponseSchema,
  PlanProjectRequestSchema,
  PlanProjectResponseSchema,
  ProjectProvisioningProgressEventSchema,
  ProjectProvisioningRunSchema,
  ProvisioningErrorCode,
  ProvisioningErrorSchema,
  ProvisioningRunState,
  ProvisioningStepState,
  PublicationApprovalMode,
  PublicationPolicySchema,
  ProvisionTeamRequestSchema,
  ProvisionTeamResponseSchema,
  RefreshProjectStepConfirmationRequestSchema,
  RefreshProjectStepConfirmationResponseSchema,
  RepoVisibility,
  RetryProjectStepRequestSchema,
  RetryProjectStepResponseSchema,
  RevokeForgeGrantRequestSchema,
  RevokePublicationConsentRequestSchema,
  StartProjectProvisioningRequestSchema,
  StartProjectProvisioningResponseSchema,
  toWireJson,
  type CreateForgeGrantRequest,
  type PlanProjectResponse,
  type ProjectProvisioningRun,
} from '@workfort/proto';
import type { Call } from './helpers';

export const TOKEN = 'example-token-51c0';

interface Answer { status: number; body: unknown }
const { SUCCEEDED, RUNNING, PENDING, CANCELLED } = ProvisioningStepState;
const answer = <S extends DescMessage>(schema: S, init: MessageInitShape<S>, status = 200): Answer => ({
  status,
  body: toWireJson(schema, create(schema, init)),
});
export const refuse = (status: number, code: ProvisioningErrorCode, message: string): Answer =>
  answer(ProvisioningErrorSchema, { code, message }, status);

export class FakeProvisioning {
  runs: ProjectProvisioningRun[] = [];
  /** Answers instead of the usual ones, by `METHOD path`. Undefined: the usual one after all. */
  override: Record<string, () => Answer | undefined> = {};
  /** What GitHub says about the repositories of a grant. */
  github = { visibility: RepoVisibility.PRIVATE, forkVisibility: RepoVisibility.PRIVATE, forkVerified: true };
  /** The board publishes, until this is revoked. */
  publishing = false;
  private revokedAt?: number;
  onPlan: (plan: PlanProjectResponse) => void = () => {};
  private plans = new Map<string, PlanProjectResponse>();
  private next = 1;

  constructor(private readonly prefix: string) {}

  handle = (call: Call): Answer | undefined => {
    const url = new URL(call.url, 'http://fort');
    if (!url.pathname.startsWith(`${this.prefix}/api/`)) return undefined;
    const path = url.pathname.slice(`${this.prefix}/api`.length);
    return this.override[`${call.method} ${path}`]?.() ?? this.usual(call.method, path, call.body);
  };

  private usual(method: string, path: string, body: unknown): Answer | undefined {
    const read = <S extends DescMessage>(schema: S) => fromWireJson(schema, body as never);
    switch (`${method} ${path}`) {
      case 'GET /flow/v1/templates':
        return { status: 200, body: [{ id: 'tpl_a', key: 'access', name: 'Access requests' }, { id: 'tpl_b', key: 'dual-forge-sdlc', name: 'Software development' }] };
      case 'GET /hive/v1/roles':
        return { status: 200, body: [{ ID: 'role-dev', Name: 'Developer' }, { ID: 'role-lead', Name: 'Project Lead' }] };
      case 'GET /hive/v1/teams':
        return { status: 200, body: [{ ID: 'team-1', Name: 'platform', Slug: 'platform', DisplayName: 'Platform' }] };
      case 'POST /hive/v1/provisioning/teams': {
        const { team } = read(ProvisionTeamRequestSchema);
        return answer(ProvisionTeamResponseSchema, { team: { id: 'team-new', name: team!.name, slug: 'new', displayName: team!.displayName } }, 201);
      }
      case 'POST /combine/api/v1/import-sources':
        read(CreateImportSourceRequestSchema);
        return answer(CreateImportSourceResponseSchema, {
          importRef: `imp_${this.next++}`, expiresAt: timestampFromMs(Date.now() + 3_600_000), source: { provider: 'github', visibility: this.github.visibility },
        }, 201);
      case 'POST /combine/api/v1/forge-grants':
        return this.grant(read(CreateForgeGrantRequestSchema));
      case 'GET /flow/v1/instances/ins_1/publication-policy':
        return this.policy();
      case 'POST /flow/v1/instances/ins_1/publication-policy/revoke':
        read(RevokePublicationConsentRequestSchema);
        this.revokedAt = Date.now();
        return this.policy();
      case 'POST /flow/v1/project-plans':
        return this.plan(read(PlanProjectRequestSchema).choices!);
      case 'POST /flow/v1/project-provisionings': {
        const { planId, clientRequestId } = read(StartProjectProvisioningRequestSchema);
        return answer(StartProjectProvisioningResponseSchema, { run: this.start(this.plans.get(planId)!, clientRequestId) }, 201);
      }
      case 'GET /flow/v1/project-provisionings':
        return answer(ListProjectProvisioningsResponseSchema, { runs: this.runs });
    }
    if (method === 'DELETE' && path.startsWith('/combine/api/v1/import-sources/')) return { status: 200, body: {} };

    if (method === 'POST' && /^\/combine\/api\/v1\/forge-grants\/[^/]+\/revoke$/.test(path)) {
      read(RevokeForgeGrantRequestSchema);
      return { status: 200, body: {} };
    }

    const run = this.runs.find((r) => path.startsWith(`/flow/v1/project-provisionings/${r.runId}`));
    if (!run) return undefined;
    const [, , , , , stepId] = path.split('/').slice(1);
    const step = run.steps.find((s) => s.stepId === stepId);
    switch (`${method} ${path.split('/').at(-1)}`) {
      case `GET ${run.runId}`:
        return answer(GetProjectProvisioningResponseSchema, { run });
      case 'POST retry':
        read(RetryProjectStepRequestSchema);
        this.set(run, { [step!.stepId]: RUNNING }, ProvisioningRunState.RUNNING);
        return answer(RetryProjectStepResponseSchema, { run });
      case 'POST confirmation': {
        const { proposedInputs } = read(RefreshProjectStepConfirmationRequestSchema);
        return answer(RefreshProjectStepConfirmationResponseSchema, {
          confirmation: {
            confirmationId: `conf_${this.next++}`,
            runId: run.runId,
            stepId: step!.stepId,
            stepRevision: step!.revision,
            proposedInputs: proposedInputs ?? { audience: AudienceScope.TEAM },
            audience: { scope: AudienceScope.TEAM, digest: 'd', summary: 'Everyone in team Platform' },
          },
        }, 201);
      }
      case 'POST confirm':
        read(ConfirmProjectStepRequestSchema);
        this.set(run, { [step!.stepId]: RUNNING }, ProvisioningRunState.RUNNING);
        return answer(ConfirmProjectStepResponseSchema, { run });
      case 'POST cancel':
        read(CancelProjectProvisioningRequestSchema);
        this.set(run, Object.fromEntries(run.steps.filter((s) => s.state !== SUCCEEDED).map((s) => [s.stepId, CANCELLED])), ProvisioningRunState.CANCELLED);
        return answer(CancelProjectProvisioningResponseSchema, { run });
    }
    return undefined;
  }

  private policy(): Answer {
    return answer(PublicationPolicySchema, {
      approvalMode: PublicationApprovalMode.HUMAN_EACH_CHANGE,
      ...(this.publishing ? { target: { provider: 'github', upstreamName: 'sea/map' }, publishGrantId: 'grant_1' } : {}),
      ...(this.revokedAt ? { consentRevokedAt: timestampFromMs(this.revokedAt) } : {}),
    });
  }

  private grant({ target, teamId, allowedActions, userEligibility }: CreateForgeGrantRequest): Answer {
    const { visibility, forkVisibility, forkVerified } = this.github;
    const name = (url: string) => url.replace('https://github.com/', '');
    const found = () => {
      switch (target.case) {
        case 'fork':
          return {
            forgeRepoId: '22', name: name(target.value.forkUrl), visibility: forkVisibility, defaultBranch: 'trunk',
            upstreamRepoId: '11', upstreamName: name(target.value.upstreamUrl), upstreamVisibility: visibility, forkVerified,
          };
        case 'newRepository':
          return { name: `${target.value.namespace}/${target.value.name}`, visibility: target.value.visibility };
        default:
          return { forgeRepoId: '11', name: name(target.value ?? ''), visibility, defaultBranch: 'trunk' };
      }
    };
    return answer(CreateForgeGrantResponseSchema, {
      grant: {
        grantId: `grant_${this.next++}`, teamId, allowedActions, userEligibility, accountId: '7', accountLogin: 'ada',
        state: ForgeGrantState.PENDING, pendingUntil: timestampFromMs(Date.now() + 3_600_000), target: { provider: 'github', ...found() },
      },
    }, 201);
  }

  private plan(c: NonNullable<PlanProjectResponse['choices']>): Answer {
    const part = (componentId: string, service: string, kind: string, name: string) => ({
      componentId, service, kind, name, availability: ComponentAvailability.AVAILABLE,
      audience: { scope: AudienceScope.TEAM, digest: 'd', summary: 'Everyone in team Platform' },
    });
    const plan = create(PlanProjectResponseSchema, {
      planId: `plan_${this.next++}`,
      expiresAt: timestampFromMs(Date.now() + 900_000),
      choices: c,
      canStart: true,
      components: [
        part('project', 'hive', 'project', c.slug),
        ...(c.repository ? [{ ...part('repository', 'combine', 'repository', c.repository.name), canPublish: !!c.repository.publicationTarget }] : []),
        part('channel', 'sharkfin', 'channel', c.channel!.name),
        part('board', 'flow', 'board', c.board!.name),
      ],
    });
    this.onPlan(plan);
    this.plans.set(plan.planId, plan);
    return answer(PlanProjectResponseSchema, plan, 201);
  }

  private start(plan: PlanProjectResponse, clientRequestId: string): ProjectProvisioningRun {
    return this.addRun({
      clientRequestId,
      teamId: plan.choices!.teamId,
      displayName: plan.choices!.displayName,
      steps: plan.components.map((c, i) => ({ stepId: c.componentId, service: c.service, kind: c.kind, title: c.name, state: i ? PENDING : RUNNING, revision: 1n })),
    });
  }

  addRun(init: MessageInitShape<typeof ProjectProvisioningRunSchema> = {}): ProjectProvisioningRun {
    const run = create(ProjectProvisioningRunSchema, {
      runId: `run_${this.next++}`,
      teamId: 'team-1',
      displayName: 'Tide map',
      state: ProvisioningRunState.RUNNING,
      eventVersion: 1n,
      steps: [
        { stepId: 'repository', service: 'combine', kind: 'repository', title: 'tide-map', state: RUNNING, revision: 1n },
        { stepId: 'channel', service: 'sharkfin', kind: 'channel', title: 'tide-map', state: PENDING, revision: 1n },
        { stepId: 'board', service: 'flow', kind: 'board', title: 'Tide map', state: PENDING, revision: 1n },
      ],
      ...(init as object),
    });
    this.runs.unshift(run);
    return run;
  }

  /** Changes a run and gives the frame that Flow would send. */
  set(run: ProjectProvisioningRun, steps: Record<string, ProvisioningStepState>, state: ProvisioningRunState, code = ProvisioningErrorCode.UNAVAILABLE): unknown {
    const ids: Record<string, string> = { channel: 'chan 1', repository: 'r1', board: 'ins_1' };
    const changed = run.steps.filter((s) => s.stepId in steps);
    for (const s of changed) {
      s.state = steps[s.stepId]!;
      s.revision += 1n;
      const failed = s.state === ProvisioningStepState.FAILED_RETRYABLE || s.state === ProvisioningStepState.WAITING_FOR_USER;
      s.error = failed ? create(ProvisioningErrorSchema, { code, message: 'Combine says why.' }) : undefined;
      if (s.state === SUCCEEDED && ids[s.kind]) {
        s.resources = create(ProjectProvisioningRunSchema, { steps: [{ resources: [{ service: s.service, kind: s.kind, id: ids[s.kind], name: s.title }] }] }).steps[0]!.resources;
      }
    }
    run.state = state;
    run.eventVersion += 1n;
    return toWireJson(ProjectProvisioningProgressEventSchema, create(ProjectProvisioningProgressEventSchema, {
      type: 'project_provisioning', runId: run.runId, eventVersion: run.eventVersion, state, changedSteps: changed, retained: run.retained, waitingReason: run.waitingReason,
    }));
  }

  finish(run: ProjectProvisioningRun): unknown {
    return this.set(run, Object.fromEntries(run.steps.map((s) => [s.stepId, SUCCEEDED])), ProvisioningRunState.SUCCEEDED);
  }
}

/** Stands in for the browser's WebSocket; `last` is the newest one. */
export class FakeSocket {
  static all: FakeSocket[] = [];
  static get last() { return FakeSocket.all.at(-1)!; }
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  sent: unknown[] = [];
  closed = false;
  constructor(readonly url: string) { FakeSocket.all.push(this); }
  send(data: string) { this.sent.push(JSON.parse(data)); }
  close() { this.closed = true; }
  frame(value: unknown) { this.onmessage?.({ data: JSON.stringify(value) }); }
}
