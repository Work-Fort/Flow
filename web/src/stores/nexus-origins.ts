// SPDX-License-Identifier: Apache-2.0
// The Nexus servers that may receive Flow's credentials (GET and PATCH /v1/settings/nexus-origins).
import { createSignal } from 'solid-js';
import {
  GetTrustedNexusOriginsResponseSchema,
  NexusCredential,
  NexusPurpose,
  PatchTrustedNexusOriginsRequestSchema,
  fromWireJson,
  toWireJson,
  type GetTrustedNexusOriginsResponse,
} from '@workfort/proto';
import { flowAPI, FlowAPIError } from '../client';
import { createResource } from '../lib/resource';

type JsonValue = Parameters<typeof fromWireJson>[1];

const PATH = '/v1/settings/nexus-origins';

/** The approval of one server for one purpose and one credential. */
export interface NexusOrigin {
  url: string;
  purpose: NexusPurpose;
  credential: NexusCredential;
}

export interface OriginChange {
  action: 'add' | 'remove';
  origin: NexusOrigin;
}

const decode = (raw: JsonValue): GetTrustedNexusOriginsResponse => fromWireJson(GetTrustedNexusOriginsResponseSchema, raw);

export const nexusOriginsAPI = {
  get: async (): Promise<GetTrustedNexusOriginsResponse> => decode(await flowAPI.get<JsonValue>(PATH)),
  /** Adds or removes one approval; Flow refuses it (409) if `revision` is not the saved one any more. */
  change: async ({ action, origin }: OriginChange, revision: bigint): Promise<GetTrustedNexusOriginsResponse> => {
    const req = fromWireJson(PatchTrustedNexusOriginsRequestSchema, {
      expected_revision: revision.toString(),
      [action]: [
        {
          url: origin.url,
          // ProtoJSON takes the numbers of enums too.
          purpose: origin.purpose,
          credential: origin.credential,
        },
      ],
    });
    return decode(await flowAPI.patch<JsonValue>(PATH, toWireJson(PatchTrustedNexusOriginsRequestSchema, req)));
  },
};

export type OriginSaveState =
  | { kind: 'idle' }
  | { kind: 'saving' }
  | { kind: 'saved' }
  /** The caller may see the approvals, but not change them. */
  | { kind: 'read-only' }
  /** Someone else changed the approvals; theirs are shown now. */
  | { kind: 'stale' }
  /** Flow doesn't take the server, purpose or credential. */
  | { kind: 'invalid' }
  /** `change` is what Flow did not save. */
  | { kind: 'failed'; change: OriginChange };

const IDLE: OriginSaveState = { kind: 'idle' };

/** The approved Nexus servers and their saver. */
export function createNexusOriginsStore() {
  const [stored, { mutate, refetch }] = createResource<GetTrustedNexusOriginsResponse>(nexusOriginsAPI.get);
  const [saveState, setSaveState] = createSignal<OriginSaveState>(IDLE);

  // One change at a time: each needs the revision that the one before it made.
  const queued: { change: OriginChange; done: (result: OriginSaveState) => void }[] = [];
  let revision = 0n;
  let saving = false;

  async function saveOne(change: OriginChange): Promise<OriginSaveState> {
    try {
      const now = await nexusOriginsAPI.change(change, revision);
      revision = now.revision;
      mutate(() => now);
      return { kind: 'saved' };
    } catch (err) {
      switch (err instanceof FlowAPIError ? err.status : undefined) {
        case 403: return { kind: 'read-only' };
        case 422: return { kind: 'invalid' };
        case 409: {
          const latest = await refetch();
          if (!latest) return { kind: 'failed', change };
          revision = latest.revision;
          return { kind: 'stale' };
        }
        default: return { kind: 'failed', change };
      }
    }
  }

  async function drain(from: bigint): Promise<void> {
    saving = true;
    revision = from;
    for (let next = queued.shift(); next; next = queued.shift()) {
      const result = await saveOne(next.change);
      if (queued.length === 0) setSaveState(result);
      next.done(result);
    }
    saving = false;
  }

  /** Saves one change, after those that wait already. Returns how it went. */
  function save(change: OriginChange): Promise<OriginSaveState> {
    const current = stored();
    if (!current) return Promise.resolve(IDLE);
    return new Promise((done) => {
      queued.push({ change, done });
      setSaveState({ kind: 'saving' });
      if (!saving) void drain(current.revision);
    });
  }

  const approve = (origin: NexusOrigin) => save({ action: 'add', origin });
  const revoke = (origin: NexusOrigin) => save({ action: 'remove', origin });

  /** Forgets how the last change went. One that still runs goes on. */
  const clearResult = () => {
    if (saveState().kind !== 'saving') setSaveState(IDLE);
  };

  /** The caller may not see the approvals. */
  const forbidden = () => stored.error instanceof FlowAPIError && stored.error.status === 403;

  return { stored, forbidden, saveState, save, approve, revoke, clearResult, reload: refetch };
}
