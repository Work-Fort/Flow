// SPDX-License-Identifier: Apache-2.0
// Asks Chat who a mention is, one name at a time and only when its card
// opens: no list of people, no WebSocket. What Chat answers depends on the
// Fort and on the viewer, so nothing outlives a change of either.
import { createSignal } from 'solid-js';
import { timestampDate } from '@bufbuild/protobuf/wkt';
import { GetSessionResponseSchema, HandleSchema, UserPresenceSchema, type Handle, type UserPresence } from '@workfort/proto';
import { getAPIBase } from '../client';
import { decodeWire } from './wire';

export type PresenceStatus = 'online' | 'away' | 'offline';

export interface PersonProfile {
  kind: 'person';
  username: string;
  /** Open: "user", "agent" or "service". */
  type: string;
  /** The role handle that led to this person. */
  heldHandle?: string;
  status: PresenceStatus;
  workItem?: string;
  lastSeen?: Date;
  /** Not in Chat's answer yet (UserPresence has no such fields). */
  model?: string;
  harness?: string;
}

export type MentionProfile =
  | PersonProfile
  /** `members`: how many of them the viewer may see. */
  | { kind: 'group'; members?: number }
  /** A role that nobody holds. */
  | { kind: 'unheld' }
  /** Unknown, hidden, refused or Chat not reachable: never said which. */
  | { kind: 'none' };

const TTL_MS = 15_000;
const TIMEOUT_MS = 10_000;
const VIEWER_RETRY_MS = 30_000;

const NONE: MentionProfile = { kind: 'none' };

/** What is known in one Fort as one viewer. Replaced, never changed over. */
interface Scope {
  base: string | null;
  profiles: Map<string, { at: number; profile: MentionProfile }>;
  /** When the viewer was asked for; undefined: not yet. */
  viewerAsked?: number;
}

/**
 * Chat's API beside Flow's: `/forts/<fort>/api/flow` has it at
 * `/forts/<fort>/api/sharkfin`. Null when Flow isn't behind such a proxy.
 */
export function sharkfinBase(flowBase: string = getAPIBase()): string | null {
  return /\/flow\/*$/.test(flowBase) ? flowBase.replace(/\/flow\/*$/, '/sharkfin') : null;
}

const newScope = (): Scope => ({ base: sharkfinBase(), profiles: new Map() });

let scope: Scope = newScope();
const [viewer, setViewer] = createSignal<string | undefined>(undefined, { ownedWrite: true });

/** The viewer's own username in Chat; undefined while (or when) not known. */
export const viewerName = viewer;

/** Forgets everything; answers still on their way are dropped. For a new Fort or viewer. */
export function resetPresence(): void {
  scope = newScope();
  setViewer(undefined);
}

/** The scope of the current Fort. */
function current(): Scope {
  if (scope.base !== sharkfinBase()) resetPresence();
  return scope;
}

class Denied extends Error {}

/** The answer's JSON, or null on 404. Throws on any other failure. */
async function getJSON(url: string, signal: AbortSignal): Promise<unknown> {
  const res = await fetch(url, { credentials: 'same-origin', cache: 'no-store', signal });
  if (res.status === 401 || res.status === 403) throw new Denied();
  if (res.status === 404) return null;
  if (!res.ok) throw new Error(`Chat answered ${res.status}`);
  return res.json();
}

/** Learns who the viewer is, once per Fort; asks again later if Chat didn't answer. */
export async function loadViewer(): Promise<void> {
  const at = current();
  if (!at.base || (at.viewerAsked !== undefined && Date.now() - at.viewerAsked < VIEWER_RETRY_MS)) return;
  at.viewerAsked = Date.now();
  try {
    const raw = await getJSON(`${at.base}/api/v1/auth/session`, AbortSignal.timeout(TIMEOUT_MS));
    if (at !== scope) return;
    // Known, or Chat can't say: either way the answer stands.
    at.viewerAsked = Infinity;
    if (raw) setViewer(decodeWire(GetSessionResponseSchema, raw).identity?.username || undefined);
  } catch (err) {
    if (at !== scope || !(err instanceof Denied)) return;
    resetPresence();
    scope.viewerAsked = Infinity;
  }
}

function person(p: UserPresence): MentionProfile {
  if (!p.username) return NONE;
  return {
    kind: 'person',
    username: p.username,
    type: p.type,
    heldHandle: p.resolvedHandle || undefined,
    status: !p.online ? 'offline' : p.state === 'idle' ? 'away' : 'online',
    workItem: p.workItem || undefined,
    lastSeen: p.lastSeen && timestampDate(p.lastSeen),
  };
}

function handle(h: Handle): MentionProfile {
  if (h.mode === 'broadcast') return { kind: 'group', members: h.members.length || undefined };
  // Held, yet there was no presence for it: its holder can't be shown.
  return h.mode === 'exclusive' && !h.holder ? { kind: 'unheld' } : NONE;
}

/**
 * Who `@name` is, for its card. Never rejects: whatever goes wrong is "none".
 * Abort `signal` when the card closes; the answer is then not kept.
 */
export async function lookupMention(name: string, signal: AbortSignal): Promise<MentionProfile> {
  const at = current();
  if (!at.base) return NONE;
  const now = Date.now();
  for (const [key, entry] of at.profiles) if (now - entry.at >= TTL_MS) at.profiles.delete(key);
  const known = at.profiles.get(name);
  if (known) return known.profile;

  const target = encodeURIComponent(name);
  const either = AbortSignal.any([signal, AbortSignal.timeout(TIMEOUT_MS)]);
  try {
    let profile = NONE;
    const presence = await getJSON(`${at.base}/api/v1/presence/${target}`, either);
    if (at !== scope) return NONE;
    if (presence) profile = person(decodeWire(UserPresenceSchema, presence));
    else {
      // Also the answer for a group and for a role that nobody holds.
      const found = await getJSON(`${at.base}/api/v1/handles/${target}`, either);
      if (found) profile = handle(decodeWire(HandleSchema, found));
    }
    if (at !== scope || signal.aborted) return NONE;
    at.profiles.set(name, { at: Date.now(), profile });
    return profile;
  } catch (err) {
    if (err instanceof Denied && at === scope) {
      // The sign-in or its rights changed: nothing learned before still counts.
      resetPresence();
      void loadViewer();
    }
    return NONE;
  }
}
