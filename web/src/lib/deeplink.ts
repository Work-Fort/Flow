// SPDX-License-Identifier: GPL-2.0-only

export type Screen = 'projects' | 'work-items' | 'agents' | 'audit';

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
}

/**
 * Parses an incoming Scope route or deep-link path into a Flow screen and
 * optional project/work-item ID.
 *
 * Supported routes (with optional `/forts/<fort>` prefix):
 *   - `/flow` | `/flow/projects`
 *   - `/flow/projects/<id>`
 *   - `/flow/projects/<id>/work-items`
 *   - `/flow/work-items` (optional `?project=<id>` or `?project_id=<id>`)
 *   - `/flow/work-items/<id>`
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
      return {
        screen: 'work-items',
        projectId: queryProject,
        workItemId,
      };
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
