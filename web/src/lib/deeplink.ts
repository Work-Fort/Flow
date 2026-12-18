// SPDX-License-Identifier: Apache-2.0

export type Screen = 'projects' | 'work-items' | 'milestones' | 'agents' | 'audit';

export interface DeepLinkDetail {
  rawRoute?: string;
  serviceRoute?: string;
  path?: string;
  search?: string;
  hash?: string;
}

export interface FlowNavigationTarget {
  screen: Screen;
  projectId?: string;
  workItemId?: string;
  instanceId?: string;
  milestoneId?: string;
  /** Milestone scope (`project`, `team` or `org`) for the milestones screen. */
  scopeType?: 'project' | 'team' | 'org';
  scopeId?: string;
}

/**
 * Parses an incoming Scope route or deep-link path into a Flow screen and
 * optional project/work-item ID.
 *
 * Supported routes (with optional `/forts/<fort>` prefix):
 *   - `/flow` | `/flow/projects`
 *   - `/flow/projects/<id>`
 *   - `/flow/projects/<id>/work-items`
 *   - `/flow/work-items` (optional `?project=<id>` or `?project_id=<id>`,
 *     and `?instance=<id>` or `?instance_id=<id>`)
 *   - `/flow/work-items/<id>` (optional `?project_id=<id>`; canonical
 *     form returned by `POST /v1/refs`)
 *   - `/flow/milestones` (optional `?scope_type=<project|team|org>` and
 *     `?scope_id=<id>`)
 *   - `/flow/milestones/<id>`
 *   - `/flow/agents`
 *   - `/flow/audit` (optional `?project=<id>` or `?project_id=<id>`)
 */
export function parseFlowRoute(raw: string | undefined | null): FlowNavigationTarget | null {
  const trimmed = raw?.trim();
  if (!trimmed) return null;

  let normalized = trimmed.startsWith('/') ? trimmed : `/${trimmed}`;
  const fortMatch = normalized.match(/^\/forts\/[^/]+(\/.*)$/);
  if (fortMatch?.[1]) {
    normalized = fortMatch[1];
  }

  let parsed: URL;
  try {
    parsed = new URL(normalized, 'http://flow.localhost');
  } catch {
    return null;
  }

  const segments = parsed.pathname.split('/').filter(Boolean);
  if (segments.length === 0 || segments[0] !== 'flow') {
    return null;
  }

  const sub = segments[1] ?? '';
  const params = new URLSearchParams(parsed.search);
  const queryProject = params.get('project_id') ?? params.get('project') ?? undefined;
  const queryInstance = params.get('instance_id') ?? params.get('instance') ?? undefined;

  switch (sub) {
    case '':
    case 'projects': {
      const projectId = segments[2] ? decodeURIComponent(segments[2]) : undefined;
      if (projectId && segments[3] === 'work-items') {
        return { screen: 'work-items', projectId };
      }
      return { screen: 'projects', projectId };
    }
    case 'work-items': {
      const workItemId = segments[2] ? decodeURIComponent(segments[2]) : undefined;
      const target: FlowNavigationTarget = { screen: 'work-items', projectId: queryProject, workItemId };
      if (queryInstance) target.instanceId = queryInstance;
      return target;
    }
    case 'milestones': {
      const target: FlowNavigationTarget = { screen: 'milestones' };
      if (segments[2]) target.milestoneId = decodeURIComponent(segments[2]);
      const st = params.get('scope_type');
      if (st === 'project' || st === 'team' || st === 'org') {
        target.scopeType = st;
        target.scopeId = params.get('scope_id') ?? (st === 'org' ? 'default' : undefined);
      } else if (queryProject) {
        target.scopeType = 'project';
        target.scopeId = queryProject;
      }
      return target;
    }
    case 'agents':
      return { screen: 'agents' };
    case 'audit':
      return { screen: 'audit', projectId: queryProject };
    default:
      return null;
  }
}

export function parseDeepLinkEvent(detail: DeepLinkDetail | null | undefined): FlowNavigationTarget | null {
  if (!detail) return null;
  if (detail.serviceRoute && detail.serviceRoute !== '/flow') {
    return null;
  }
  const combined = detail.path
    ? `${detail.path}${detail.search ?? ''}${detail.hash ?? ''}`
    : detail.rawRoute;
  return parseFlowRoute(combined);
}

/** One-shot jump params a host may append; Flow never keeps them in the URL. */
export const JUMP_PARAMS = ['seq', 'message_id', 'messageId'] as const;

function withQuery(path: string, params: [string, string | undefined | null][]): string {
  const q = new URLSearchParams();
  for (const [k, v] of params) if (v) q.set(k, v);
  const s = q.toString();
  return s ? `${path}?${s}` : path;
}

/**
 * Formats a Flow navigation target as a URL under `base` (`/flow` or
 * `/forts/<fort>/flow`). Inverse of {@link parseFlowRoute}: every emitted URL
 * parses back to the same screen and selection.
 */
export function formatFlowRoute(base: string, target: FlowNavigationTarget): string {
  const enc = encodeURIComponent;
  switch (target.screen) {
    case 'projects':
      return target.projectId ? `${base}/projects/${enc(target.projectId)}` : `${base}/projects`;
    case 'work-items':
      if (target.workItemId) {
        return withQuery(`${base}/work-items/${enc(target.workItemId)}`, [['project_id', target.projectId]]);
      }
      return withQuery(`${base}/work-items`, [
        ['project_id', target.projectId],
        ['instance_id', target.instanceId],
      ]);
    case 'milestones': {
      if (target.milestoneId) return `${base}/milestones/${enc(target.milestoneId)}`;
      const { scopeType, scopeId } = target;
      if (!scopeType || !scopeId || (scopeType === 'org' && scopeId === 'default')) return `${base}/milestones`;
      return withQuery(`${base}/milestones`, [
        ['scope_type', scopeType],
        ['scope_id', scopeId],
      ]);
    }
    case 'agents':
      return `${base}/agents`;
    case 'audit':
      return withQuery(`${base}/audit`, [['project_id', target.projectId]]);
  }
}
