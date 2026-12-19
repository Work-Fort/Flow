// SPDX-License-Identifier: Apache-2.0
// Hive principal directory proxied by Flow (GET /v1/principals), used to pick
// and show assignees. Work items store a principal's canonical `principal`
// in `assigned_agent_id`.
import { flowAPI } from '../client';

export interface Principal {
  /** `user` or `agent`. */
  kind: string;
  principal: string;
  username: string;
  display_name: string;
  teams?: string[];
  team_id?: string;
  is_lead?: boolean;
  enabled?: boolean;
}

export interface PrincipalDirectory {
  principals: Principal[];
  /** False when Flow has no reachable Hive directory (`principals` is empty). */
  available: boolean;
}

export interface PrincipalGroups {
  humans: Principal[];
  agents: Principal[];
}

const UNAVAILABLE: PrincipalDirectory = { principals: [], available: false };

let cache: Promise<PrincipalDirectory> | null = null;

/**
 * Loads the directory once per page (shared by every picker). A failed load
 * degrades to an unavailable directory and is retried on the next call.
 */
export function loadPrincipals(): Promise<PrincipalDirectory> {
  if (!cache) {
    cache = flowAPI
      .get<PrincipalDirectory>('/v1/principals')
      .then((d) => ({ principals: d?.principals ?? [], available: !!d?.available }))
      .catch(() => {
        cache = null;
        return UNAVAILABLE;
      });
  }
  return cache;
}

/** Forgets the loaded directory (tests, or after Hive comes back). */
export function resetPrincipalsCache() {
  cache = null;
}

/** Display label of a principal: its display name, else `@username`, else the ID. */
export function principalName(p: Principal): string {
  return p.display_name || (p.username ? `@${p.username}` : p.principal);
}

const byName = (a: Principal, b: Principal) => principalName(a).localeCompare(principalName(b));

/**
 * Splits enabled principals into Humans (kind `user`) and Agents (every
 * other kind), each sorted by name.
 */
export function groupPrincipals(list: readonly Principal[] | undefined): PrincipalGroups {
  const humans: Principal[] = [];
  const agents: Principal[] = [];
  for (const p of list ?? []) {
    if (p.enabled === false || !p.principal) continue;
    (p.kind?.toLowerCase() === 'user' ? humans : agents).push(p);
  }
  return { humans: humans.sort(byName), agents: agents.sort(byName) };
}

/**
 * Finds the principal an assignee value refers to: by canonical principal,
 * else by username (with or without `@`).
 */
export function findPrincipal(list: readonly Principal[] | undefined, id: string | undefined | null): Principal | undefined {
  if (!id) return undefined;
  const bare = id.startsWith('@') ? id.slice(1) : id;
  return (list ?? []).find((p) => p.principal === id) ?? (list ?? []).find((p) => !!p.username && p.username === bare);
}

/** Display label of an assignee value; the raw value when the directory does not know it. */
export function assigneeLabel(list: readonly Principal[] | undefined, id: string | undefined | null): string {
  if (!id) return 'Unassigned';
  const p = findPrincipal(list, id);
  return p ? principalName(p) : id;
}
