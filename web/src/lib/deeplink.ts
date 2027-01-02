// SPDX-License-Identifier: Apache-2.0

export type Screen = 'inbox' | 'projects' | 'boards' | 'work-items' | 'milestones' | 'agents' | 'audit' | 'settings' | 'share';

/**
 * Facets of the cross-project issue queue (`/flow/inbox`, `/flow/work-items`),
 * kept in the URL under the same names `GET /v1/items` takes.
 */
export interface QueueFilters {
  q?: string;
  assignee?: string;
  project_id?: string;
  instance_id?: string;
  template_id?: string;
  priority?: string;
  /** Comma-separated; an item must have all of them. */
  tag?: string;
  state?: string;
  action_kind?: string;
  sort?: string;
  /** Action Queue: how far ahead it looks (`86400s`, or `all`), when that is not the person's own default. */
  due_within?: string;
  offset?: string;
}

/** Queue facets in URL order. */
export const QUEUE_FILTER_KEYS = [
  'q',
  'assignee',
  'project_id',
  'instance_id',
  'template_id',
  'priority',
  'tag',
  'state',
  'action_kind',
  'sort',
  'due_within',
  'offset',
] as const satisfies readonly (keyof QueueFilters)[];

/** Legacy aliases accepted on read. */
const FILTER_ALIASES: Partial<Record<keyof QueueFilters, string>> = { project_id: 'project', instance_id: 'instance' };

/** The facets set in `params` (blank values dropped). */
export function readQueueFilters(params: URLSearchParams): QueueFilters {
  const out: QueueFilters = {};
  for (const k of QUEUE_FILTER_KEYS) {
    const alias = FILTER_ALIASES[k];
    const v = (params.get(k) ?? (alias ? params.get(alias) : null))?.trim();
    if (v) out[k] = v;
  }
  return out;
}

/** The set facets of `f`, in URL order. */
export function queueFilterEntries(f: QueueFilters | undefined): [keyof QueueFilters, string][] {
  const out: [keyof QueueFilters, string][] = [];
  for (const k of QUEUE_FILTER_KEYS) {
    const v = f?.[k];
    if (v) out.push([k, v]);
  }
  return out;
}

export interface DeepLinkDetail {
  rawRoute?: string;
  serviceRoute?: string;
  path?: string;
  search?: string;
  hash?: string;
}

/** The pages to share a workflow, by their path after `/share`. */
export const SHARE_PAGES = ['names', 'screens', 'steps', 'effects', 'connections'] as const;
export type SharePage = (typeof SHARE_PAGES)[number];

export interface FlowNavigationTarget {
  screen: Screen;
  projectId?: string;
  /** Projects: the wizard for a new project. */
  newProject?: boolean;
  /** New project: the setup it shows. */
  runId?: string;
  workItemId?: string;
  instanceId?: string;
  milestoneId?: string;
  /** Milestone scope (`project`, `team` or `org`) for the milestones screen. */
  scopeType?: 'project' | 'team' | 'org';
  scopeId?: string;
  /** Work items: the per-instance board instead of the cross-project queue. */
  board?: boolean;
  /** Share: the workflow, by ID or key. */
  templateId?: string;
  /** Share: a page of it; the first one without. */
  sharePage?: SharePage;
  /** Share, names and screens: the group of texts or the example that is open. */
  shareText?: string;
  /** Boards list: search by name. */
  boardQuery?: string;
  /** Boards: the page that sets up a new board from this template (ID or key). */
  setupTemplate?: string;
  /** Inbox / work-item queue facets. */
  filters?: QueueFilters;
  /** Inbox / work-item queue: the item open in the slide-over drawer. */
  drawerItemId?: string;
}

/**
 * Parses an incoming Scope route or deep-link path into a Flow screen and
 * optional project/work-item ID.
 *
 * Supported routes (with optional `/forts/<fort>` prefix):
 *   - `/flow` | `/flow/inbox` (Action Queue, the landing screen; queue facets
 *     and `?item=<id>` for the open drawer)
 *   - `/flow/projects`
 *   - `/flow/projects/new` (the project wizard, optional `?run=<id>` for a
 *     setup that was started)
 *   - `/flow/projects/<id>`
 *   - `/flow/projects/<id>/work-items` (the project's board)
 *   - `/flow/boards` (all boards, optional `?q=<name>`)
 *   - `/flow/boards?setup=<template>` (sets up a board from a template, by ID
 *     or key; where the App Store's "Set up" leads. A Flow without this page
 *     shows all boards)
 *   - `/flow/templates/<id>/share[/names|screens|steps|effects|connections]`
 *     (share a workflow to the store, optional `?instance_id=<id>` for the
 *     board whose rules go along, and `?text=<texts>` under `names`
 *     and `screens`)
 *   - `/flow/work-items` (cross-project issue queue: queue facets such as
 *     `?project_id=`, `?instance_id=`, `?assignee=`, `?q=`, plus `?item=<id>`;
 *     `?project=` / `?instance=` are accepted aliases)
 *   - `/flow/work-items?view=board` (per-instance board, optional
 *     `?project_id=<id>` and `?instance_id=<id>`; the form `POST /v1/refs`
 *     returns for an instance)
 *   - `/flow/work-items/<id>` (optional `?project_id=<id>`; canonical
 *     form returned by `POST /v1/refs`)
 *   - `/flow/milestones` (optional `?scope_type=<project|team|org>` and
 *     `?scope_id=<id>`)
 *   - `/flow/milestones/<id>`
 *   - `/flow/agents`
 *   - `/flow/audit` (optional `?project=<id>` or `?project_id=<id>`)
 *   - `/flow/settings`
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

  const queue = (screen: 'inbox' | 'work-items'): FlowNavigationTarget => {
    const target: FlowNavigationTarget = { screen, filters: readQueueFilters(params) };
    const item = params.get('item')?.trim();
    if (item) target.drawerItemId = item;
    return target;
  };

  switch (sub) {
    case '':
    case 'inbox':
      return queue('inbox');
    case 'projects': {
      if (segments[2] === 'new' && !segments[3]) {
        return { screen: 'projects', newProject: true, runId: params.get('run')?.trim() || undefined };
      }
      const projectId = segments[2] ? decodeURIComponent(segments[2]) : undefined;
      if (projectId && segments[3] === 'work-items') {
        return { screen: 'work-items', board: true, projectId };
      }
      return { screen: 'projects', projectId };
    }
    case 'boards': {
      const setupTemplate = params.get('setup')?.trim();
      if (setupTemplate) return { screen: 'boards', setupTemplate };
      const q = params.get('q')?.trim();
      return q ? { screen: 'boards', boardQuery: q } : { screen: 'boards' };
    }
    case 'templates': {
      if (!segments[2] || segments[3] !== 'share') return null;
      const target: FlowNavigationTarget = { screen: 'share', templateId: decodeURIComponent(segments[2]) };
      const page = SHARE_PAGES.find((p) => p === segments[4]);
      if (page) target.sharePage = page;
      const text = params.get('text');
      if ((page === 'names' || page === 'screens') && text) target.shareText = text;
      if (queryInstance) target.instanceId = queryInstance;
      return target;
    }
    case 'work-items': {
      if (segments[2]) {
        return { screen: 'work-items', projectId: queryProject, workItemId: decodeURIComponent(segments[2]) };
      }
      if (params.get('view') !== 'board') return queue('work-items');
      const target: FlowNavigationTarget = { screen: 'work-items', board: true, projectId: queryProject };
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
    case 'settings':
      return { screen: 'settings' };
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
  const queue = (path: string) =>
    withQuery(path, [...queueFilterEntries(target.filters), ['item', target.drawerItemId]]);
  switch (target.screen) {
    case 'inbox':
      return queue(`${base}/inbox`);
    case 'projects':
      if (target.newProject) return withQuery(`${base}/projects/new`, [['run', target.runId]]);
      return target.projectId ? `${base}/projects/${enc(target.projectId)}` : `${base}/projects`;
    case 'boards':
      if (target.setupTemplate) return withQuery(`${base}/boards`, [['setup', target.setupTemplate]]);
      return withQuery(`${base}/boards`, [['q', target.boardQuery?.trim()]]);
    case 'share':
      if (!target.templateId) return `${base}/boards`;
      return withQuery(`${base}/templates/${enc(target.templateId)}/share${target.sharePage ? `/${target.sharePage}` : ''}`, [
        ['instance_id', target.instanceId],
        ['text', target.sharePage === 'names' || target.sharePage === 'screens' ? target.shareText : undefined],
      ]);
    case 'work-items':
      if (target.workItemId) {
        return withQuery(`${base}/work-items/${enc(target.workItemId)}`, [['project_id', target.projectId]]);
      }
      if (!target.board) return queue(`${base}/work-items`);
      return withQuery(`${base}/work-items`, [
        ['view', 'board'],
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
    case 'settings':
      return `${base}/settings`;
  }
}
