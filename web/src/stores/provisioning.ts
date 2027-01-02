// SPDX-License-Identifier: Apache-2.0
// Setting up a project: Flow's plans and runs, and what the person does
// directly before there is a plan: a new team in Hive, and reading a private
// repository or a grant to publish in Combine. A GitHub token goes to Combine
// only; Flow gets the reference or the grant's ID that Combine answers with.
import type { DescMessage, MessageInitShape, MessageShape } from '@bufbuild/protobuf';
import {
  CancelProjectProvisioningRequestSchema,
  CancelProjectProvisioningResponseSchema,
  ConfirmProjectStepRequestSchema,
  ConfirmProjectStepResponseSchema,
  CreateForgeGrantRequestSchema,
  CreateForgeGrantResponseSchema,
  CreateImportSourceRequestSchema,
  CreateImportSourceResponseSchema,
  GetProjectProvisioningResponseSchema,
  ListProjectProvisioningsResponseSchema,
  PlanProjectRequestSchema,
  PlanProjectResponseSchema,
  ProvisioningErrorCode,
  ProvisioningErrorSchema,
  ProvisionTeamRequestSchema,
  ProvisionTeamResponseSchema,
  PublicationPolicySchema,
  RefreshProjectStepConfirmationRequestSchema,
  RefreshProjectStepConfirmationResponseSchema,
  RetryProjectStepRequestSchema,
  RetryProjectStepResponseSchema,
  RevokeForgeGrantRequestSchema,
  RevokePublicationConsentRequestSchema,
  RoleRecordSchema,
  StartProjectProvisioningRequestSchema,
  StartProjectProvisioningResponseSchema,
  TeamRecordSchema,
  WorkflowTemplateSchema,
  type CreateImportSourceResponse,
  type ForgeGrant,
  type PlanProjectResponse,
  type ProjectProvisioningRun,
  type ProjectStepConfirmation,
  type PublicationPolicy,
  type RoleRecord,
  type TeamRecord,
  type WorkflowTemplate,
} from '@workfort/proto';
import { getAPIBase } from '../client';
import { decodeList, decodeWire, encodeWire } from '../lib/wire';

const enc = encodeURIComponent;

/** `/forts/<fort>`, or empty when Flow runs without a fort. */
export const fortPrefix = (fort: string | undefined) => (fort ? `/forts/${enc(fort)}` : '');

/** A call that was refused or got no answer. `message` is the service's own, or empty. */
export class ProvisioningFailure extends Error {
  constructor(
    readonly status: number,
    message = '',
    readonly code = ProvisioningErrorCode.UNSPECIFIED
  ) {
    super(message);
    this.name = 'ProvisioningFailure';
  }
}

/** What the service said about a failure. Empty when it said nothing readable. */
export const failureText = (e: unknown): string => (e instanceof ProvisioningFailure ? e.message : '');

/** A key for one request, which stays the same when that request is sent again. */
export const newKey = () =>
  [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, '0')).join('');

export async function request(method: string, url: string, body?: unknown, signal?: AbortSignal): Promise<unknown> {
  let res: Response;
  try {
    res = await fetch(url, {
      method,
      signal,
      credentials: 'same-origin',
      headers: { accept: 'application/json', ...(body === undefined ? {} : { 'content-type': 'application/json' }) },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ProvisioningFailure(0);
  }
  const answer: unknown = await res.json().catch(() => undefined);
  if (res.ok) return answer;
  let message = '';
  let code = ProvisioningErrorCode.UNSPECIFIED;
  try {
    ({ message, code } = decodeWire(ProvisioningErrorSchema, answer));
  } catch {
    // Not a refusal of this contract, for example a proxy's own answer.
  }
  throw new ProvisioningFailure(res.status, message, code);
}

/** Sends `input` as a `takes` and reads the answer as a `gives`. */
async function send<T extends DescMessage, G extends DescMessage>(
  gives: G,
  url: string,
  takes: T,
  input: MessageInitShape<T>
): Promise<MessageShape<G>> {
  return decodeWire(gives, await request('POST', url, encodeWire(takes, input)));
}

function must<T>(value: T | undefined): T {
  if (value === undefined) throw new ProvisioningFailure(200);
  return value;
}

/** The calls of the wizard and of a running setup, in one fort. */
export function createProvisioningAPI(fort: string | undefined) {
  const flow = `${getAPIBase()}/v1`;
  const hive = `${fortPrefix(fort)}/api/hive/v1`;
  const combine = `${fortPrefix(fort)}/api/combine/api/v1`;
  const runs = `${flow}/project-provisionings`;
  const step = (runId: string, stepId: string) => `${runs}/${enc(runId)}/steps/${enc(stepId)}`;

  return {
    // --- Before the plan ---
    listTemplates: async (signal?: AbortSignal): Promise<WorkflowTemplate[]> =>
      decodeList(WorkflowTemplateSchema, await request('GET', `${flow}/templates`, undefined, signal), 'templates'),

    listRoles: async (signal?: AbortSignal): Promise<RoleRecord[]> =>
      decodeList(RoleRecordSchema, await request('GET', `${hive}/roles`, undefined, signal), 'roles'),

    listTeams: async (signal?: AbortSignal): Promise<TeamRecord[]> =>
      decodeList(TeamRecordSchema, await request('GET', `${hive}/teams`, undefined, signal), 'teams'),

    createTeam: async (name: string, idempotencyKey: string): Promise<TeamRecord> =>
      must(
        (
          await send(ProvisionTeamResponseSchema, `${hive}/provisioning/teams`, ProvisionTeamRequestSchema, {
            idempotencyKey,
            team: { name, displayName: name },
          })
        ).team
      ),

    // Only these two requests have the GitHub token.
    createImportSource: (input: MessageInitShape<typeof CreateImportSourceRequestSchema>): Promise<CreateImportSourceResponse> =>
      send(CreateImportSourceResponseSchema, `${combine}/import-sources`, CreateImportSourceRequestSchema, input),

    dropImportSource: async (importRef: string): Promise<void> => {
      await request('DELETE', `${combine}/import-sources/${enc(importRef)}`);
    },

    createGrant: async (input: MessageInitShape<typeof CreateForgeGrantRequestSchema>): Promise<ForgeGrant> =>
      must((await send(CreateForgeGrantResponseSchema, `${combine}/forge-grants`, CreateForgeGrantRequestSchema, input)).grant),

    revokeGrant: async (grantId: string, idempotencyKey: string): Promise<void> => {
      const body = encodeWire(RevokeForgeGrantRequestSchema, { idempotencyKey, reason: '' });
      await request('POST', `${combine}/forge-grants/${enc(grantId)}/revoke`, body);
    },

    // --- What the board may publish, after the setup ---
    getPublicationPolicy: async (instanceId: string, signal?: AbortSignal): Promise<PublicationPolicy> =>
      decodeWire(PublicationPolicySchema, await request('GET', `${flow}/instances/${enc(instanceId)}/publication-policy`, undefined, signal)),

    /** Flow stops at once, and has Combine revoke the grant. */
    revokePublication: (instanceId: string, idempotencyKey: string): Promise<PublicationPolicy> =>
      send(PublicationPolicySchema, `${flow}/instances/${enc(instanceId)}/publication-policy/revoke`, RevokePublicationConsentRequestSchema, {
        idempotencyKey,
      }),

    // --- Plans and runs ---
    planProject: (choices: MessageInitShape<typeof PlanProjectRequestSchema>['choices']): Promise<PlanProjectResponse> =>
      send(PlanProjectResponseSchema, `${flow}/project-plans`, PlanProjectRequestSchema, { choices }),

    startRun: async (planId: string, clientRequestId: string): Promise<ProjectProvisioningRun> =>
      must((await send(StartProjectProvisioningResponseSchema, runs, StartProjectProvisioningRequestSchema, { planId, clientRequestId })).run),

    /** The setups that aren't finished, newest first. */
    listActiveRuns: async (signal?: AbortSignal): Promise<ProjectProvisioningRun[]> =>
      decodeWire(ListProjectProvisioningsResponseSchema, await request('GET', `${runs}?active_only=true&page_size=20`, undefined, signal)).runs,

    getRun: async (runId: string, signal?: AbortSignal): Promise<ProjectProvisioningRun> =>
      must(decodeWire(GetProjectProvisioningResponseSchema, await request('GET', `${runs}/${enc(runId)}`, undefined, signal)).run),

    retryStep: async (runId: string, stepId: string, idempotencyKey: string): Promise<ProjectProvisioningRun> =>
      must((await send(RetryProjectStepResponseSchema, `${step(runId, stepId)}/retry`, RetryProjectStepRequestSchema, { idempotencyKey })).run),

    refreshConfirmation: async (
      runId: string,
      stepId: string,
      input: MessageInitShape<typeof RefreshProjectStepConfirmationRequestSchema>
    ): Promise<ProjectStepConfirmation> =>
      must(
        (await send(RefreshProjectStepConfirmationResponseSchema, `${step(runId, stepId)}/confirmation`, RefreshProjectStepConfirmationRequestSchema, input))
          .confirmation
      ),

    confirmStep: async (runId: string, stepId: string, confirmationId: string, idempotencyKey: string): Promise<ProjectProvisioningRun> =>
      must(
        (await send(ConfirmProjectStepResponseSchema, `${step(runId, stepId)}/confirm`, ConfirmProjectStepRequestSchema, { confirmationId, idempotencyKey }))
          .run
      ),

    cancelRun: async (runId: string, idempotencyKey: string): Promise<ProjectProvisioningRun> =>
      must(
        (await send(CancelProjectProvisioningResponseSchema, `${runs}/${enc(runId)}/cancel`, CancelProjectProvisioningRequestSchema, { idempotencyKey })).run
      ),
  };
}

export type ProvisioningAPI = ReturnType<typeof createProvisioningAPI>;
