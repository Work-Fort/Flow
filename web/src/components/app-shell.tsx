// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, flush, For, onSettled, Show } from 'solid-js';
import { flowAPI } from '../client';
import {
  formatFlowRoute,
  JUMP_PARAMS,
  parseDeepLinkEvent,
  parseFlowRoute,
  type DeepLinkDetail,
  type FlowNavigationTarget,
  type QueueFilters,
  type Screen,
} from '../lib/deeplink';
import { adoptStyles } from '../lib/adopt-styles';
import { useBusy } from '../lib/busy';
import { hasUnsentDrafts } from '../lib/item-drafts';
import { createResource } from '../lib/resource';
import { createSectionAccess } from '../stores/access';
import { badgeCount, searchAPI, type SearchEntry } from '../stores/search';
import type { Project } from '../stores/projects';
import type { WorkItem } from '../stores/work-items';
import type { Instance } from '../stores/instances';
import { ActionQueue, type QueueNavigation } from './action-queue';
import { AgentPoolView } from './agent-pool-view';
import { AuditLogView } from './audit-log-view';
import { BoardsView } from './boards-view';
import { MilestonesView, type MilestoneScope } from './milestones-view';
import { isPlainClick } from './primitives/item-link';
import { ProjectDetail } from './project-detail';
import { ProjectList } from './project-list';
import { ProjectWizard } from './project-wizard';
import { ShareView } from './share-view';
import { SettingsView } from './settings-view';
import { TemplateSetup } from './template-setup';
import { WorkItemDetail } from './work-item-detail';
import { Workspace } from './workspace';

interface NavEntry {
  screen: Screen;
  label: string;
  path: string;
  /** Outline icon: paths on a 24 by 24 grid. */
  icon: string;
  /** Shown only to callers who may open it. */
  gated?: 'projects' | 'agents' | 'audit';
}

/** The sections, in the order of the sidebar. */
const NAV: NavEntry[] = [
  { screen: 'inbox', label: 'Action Queue', path: 'inbox', icon: 'M5 4h14a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1M4 13h4l2 3h4l2-3h4' },
  { screen: 'work-items', label: 'Issues', path: 'work-items', icon: 'M12 3a9 9 0 1 0 0 18a9 9 0 0 0 0-18M12 11a1 1 0 1 0 0 2a1 1 0 0 0 0-2' },
  { screen: 'boards', label: 'Boards', path: 'boards', icon: 'M3 4h5v16H3zM10 4h5v9h-5zM17 4h4v12h-4z' },
  { screen: 'milestones', label: 'Milestones', path: 'milestones', icon: 'M5 21V4h14l-3 5l3 5H5' },
  { screen: 'projects', label: 'Projects', path: 'projects', gated: 'projects', icon: 'M3 6a1 1 0 0 1 1-1h5l2 3h9a1 1 0 0 1 1 1v9a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1z' },
  { screen: 'agents', label: 'Agents', path: 'agents', gated: 'agents', icon: 'M12 4v4M7 8h10a2 2 0 0 1 2 2v7a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2v-7a2 2 0 0 1 2-2M2 13v2M22 13v2M9 13v1M15 13v1' },
  { screen: 'audit', label: 'Audit', path: 'audit', gated: 'audit', icon: 'M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1M14 3v5h5M9 13h6M9 17h6' },
  { screen: 'settings', label: 'Settings', path: 'settings', icon: 'M3 7h10M17 7h4M15 5a2 2 0 1 0 0 4a2 2 0 0 0 0-4M3 17h4M11 17h10M9 15a2 2 0 1 0 0 4a2 2 0 0 0 0-4' },
];
const FLOW_ICON = 'M4 3h4a1 1 0 0 1 1 1v4a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1M16 15h4a1 1 0 0 1 1 1v4a1 1 0 0 1-1 1h-4a1 1 0 0 1-1-1v-4a1 1 0 0 1 1-1M6 9v7a2 2 0 0 0 2 2h7';

/** Beside the sidebar the page keeps 32px at its sides, so four lanes of a
 *  board fit on a 1440px screen; narrow screens keep the theme's gutter. */
const GUTTER = 'clamp(1rem, calc(4vw * var(--void-rhythm)), 2rem)';

/** Long names wrap instead of making their row, and with it the page, wider than the window. */
const SHELL_CSS = `
[data-page] { overflow-wrap: break-word; }
[data-page] void-tag {
  min-inline-size: 0;
  max-inline-size: 100%;
  padding-block: 1px;
  line-height: var(--void-leading-tight);
  white-space: normal;
  overflow-wrap: anywhere;
}
[data-page] void-card-body [data-void-type="caption"] { min-inline-size: 0; overflow-wrap: anywhere; }
/* The names of moves come from the workflow. */
[data-page] void-button:is([data-transition], [data-action="confirm-move"]) {
  min-inline-size: 0;
  max-inline-size: 100%;
  white-space: normal;
  text-align: center;
}
`;

function Icon(props: { path: string }) {
  return (
    <svg viewBox="0 0 24 24" width="1.25em" height="1.25em" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" style={{ flex: 'none' }}>
      <path d={props.path} />
    </svg>
  );
}

export function AppShell(props: { connected: boolean; route?: string; fort?: string }) {
  adoptStyles(SHELL_CSS);
  // A closed quick view keeps what was typed in it only until the page reloads.
  useBusy(hasUnsentDrafts);
  const [screen, setScreen] = createSignal<Screen>('inbox');
  // Cross-project issue queue (Action Queue / All Issues): facets and the
  // item open in its quick view. `board` shows the per-instance workspace instead.
  const [queueFilters, setQueueFilters] = createSignal<QueueFilters>({});
  const [drawerItemId, setDrawerItemId] = createSignal<string | null>(null);
  const [board, setBoard] = createSignal(false);
  const [boardQuery, setBoardQuery] = createSignal('');
  // The template that the Boards screen sets up a new board from.
  const [setupTemplate, setSetupTemplate] = createSignal<string | null>(null);
  // Screen the detail view's "back" returns to.
  const [detailFrom, setDetailFrom] = createSignal<Screen>('work-items');
  const [summary, { refetch: refetchSummary }] = createResource(() =>
    searchAPI.actionSummary().catch(() => undefined)
  );
  const [selectedProject, setSelectedProject] = createSignal<Project | null>(null);
  const [selectedWorkItemId, setSelectedWorkItemId] = createSignal<string | null>(null);
  const [selectedWorkItem, setSelectedWorkItem] = createSignal<WorkItem | null>(null);
  const [selectedInstanceId, setSelectedInstanceId] = createSignal<string | null>(null);
  const [milestoneTarget, setMilestoneTarget] = createSignal<{ scope: MilestoneScope | null; id: string | null; seq: number }>({ scope: null, id: null, seq: 0 });
  // What the milestones screen currently shows, for the URL. Kept apart from
  // `milestoneTarget` so a user scope change does not remount the view.
  const [milestoneView, setMilestoneView] = createSignal<{ scope: MilestoneScope | null; id: string | null }>({ scope: null, id: null });

  function openWorkItem(id: string | null, item?: WorkItem | null) {
    setSelectedWorkItemId(id);
    setSelectedWorkItem(item ?? null);
  }

  function openFromBoard(item: WorkItem, inst: Instance) {
    setDetailFrom('work-items');
    setSelectedInstanceId(inst.id);
    openWorkItem(item.id, item);
    syncUrl('push');
  }
  // The project wizard, and the setup it shows once one runs.
  const [wizard, setWizard] = createSignal<{ runId?: string } | null>(null);

  // The workflow that is being shared, and the page of it.
  const [share, setShare] = createSignal<Pick<FlowNavigationTarget, 'templateId' | 'sharePage' | 'shareText' | 'instanceId'>>({});
  const shareTemplate = createMemo(() => share().templateId);

  const base = () => `${props.fort ? `/forts/${encodeURIComponent(props.fort)}` : ''}/flow`;
  const itemHref = (wi: Pick<WorkItem, 'id'>) => `${base()}/work-items/${encodeURIComponent(wi.id)}`;
  const projectScope = (): MilestoneScope | null => {
    const p = selectedProject();
    return p ? { scope_type: 'project', scope_id: p.id } : null;
  };

  /** The navigation target matching what is currently on screen. */
  function currentTarget(): FlowNavigationTarget {
    const s = screen();
    const projectId = selectedProject()?.id;
    switch (s) {
      case 'inbox':
        return { screen: s, filters: queueFilters(), drawerItemId: drawerItemId() ?? undefined };
      case 'projects':
        return wizard() ? { screen: s, newProject: true, runId: wizard()!.runId } : { screen: s, projectId };
      case 'work-items': {
        const workItemId = selectedWorkItemId() ?? undefined;
        if (workItemId) return { screen: s, projectId, workItemId };
        if (!board()) return { screen: s, filters: queueFilters(), drawerItemId: drawerItemId() ?? undefined };
        return { screen: s, board: true, projectId, instanceId: selectedInstanceId() ?? undefined };
      }
      case 'boards':
        return setupTemplate() ? { screen: s, setupTemplate: setupTemplate()! } : { screen: s, boardQuery: boardQuery() };
      case 'share':
        return { screen: s, ...share() };
      case 'milestones': {
        const v = milestoneView();
        const scope = v.scope ?? projectScope();
        return { screen: s, milestoneId: v.id ?? undefined, scopeType: scope?.scope_type, scopeId: scope?.scope_id };
      }
      case 'agents':
      case 'settings':
        return { screen: s };
      case 'audit':
        return { screen: s, projectId };
    }
  }

  function underFlow(pathname: string): boolean {
    return [base(), '/flow'].some((b) => pathname === b || pathname.startsWith(`${b}/`));
  }

  /**
   * Reflects a user navigation in `window.location` (Scope's MFE route-sync
   * contract, #workfort#1538). Only touches the URL while it is Flow's, and
   * never for external restores (initial route, deep links, popstate).
   */
  function syncUrl(mode: 'push' | 'replace', target?: FlowNavigationTarget) {
    flush();
    const next = formatFlowRoute(base(), target ?? currentTarget());
    const { pathname, search } = window.location;
    if (next === `${pathname}${search}` || !underFlow(pathname)) return;
    if (mode === 'push') window.history.pushState(null, '', next);
    else window.history.replaceState(null, '', next);
  }

  /** Drops one-shot jump params a host left in Flow's URL. */
  function stripJumpParams() {
    const { pathname, search, hash } = window.location;
    if (!underFlow(pathname)) return;
    const params = new URLSearchParams(search);
    if (!JUMP_PARAMS.some((k) => params.has(k))) return;
    for (const k of JUMP_PARAMS) params.delete(k);
    const q = params.toString();
    window.history.replaceState(window.history.state, '', `${pathname}${q ? `?${q}` : ''}${hash}`);
  }

  /**
   * Milestones nav click: show the unfocused list in the default scope, so a
   * stale deep link or user scope change never leaves URL and view apart.
   * Remounts the view only when it is not already in that state.
   */
  function resetMilestones() {
    const t = milestoneTarget();
    const v = milestoneView();
    if (t.scope || t.id || v.scope || v.id) {
      setMilestoneTarget((cur) => ({ scope: null, id: null, seq: cur.seq + 1 }));
    }
    setMilestoneView({ scope: null, id: null });
  }

  let applySeq = 0;
  async function applyTarget(target: FlowNavigationTarget | null) {
    if (!target) return;
    const seq = ++applySeq;
    setScreen(target.screen);
    if (target.screen === 'milestones') {
      const scope: MilestoneScope =
        target.scopeType && target.scopeId
          ? { scope_type: target.scopeType, scope_id: target.scopeId }
          : { scope_type: 'org', scope_id: 'default' };
      setMilestoneTarget((t) => ({ scope, id: target.milestoneId ?? null, seq: t.seq + 1 }));
      setMilestoneView({ scope, id: target.milestoneId ?? null });
      return;
    }
    if (target.screen === 'inbox' || (target.screen === 'work-items' && !target.board && !target.workItemId)) {
      setBoard(false);
      openWorkItem(null);
      setQueueFilters(target.filters ?? {});
      setDrawerItemId(target.drawerItemId ?? null);
      return;
    }
    setDrawerItemId(null);
    if (target.screen === 'boards') {
      openWorkItem(null);
      setBoardQuery(target.boardQuery ?? '');
      setSetupTemplate(target.setupTemplate ?? null);
      return;
    }
    if (target.screen === 'share') {
      openWorkItem(null);
      const { templateId, sharePage, shareText, instanceId } = target;
      setShare({ templateId, sharePage, shareText, instanceId });
      return;
    }
    if (target.screen === 'work-items') {
      setBoard(!!target.board);
      setSelectedInstanceId(target.instanceId ?? null);
      // The detail view loads the item itself; open it immediately.
      if (target.workItemId && !selectedWorkItemId()) setDetailFrom('work-items');
      openWorkItem(target.workItemId ?? null);
    } else if (target.screen === 'projects') {
      openWorkItem(null);
      setWizard(target.newProject ? { runId: target.runId } : null);
      if (target.newProject) return;
    }
    if (target.screen === 'agents' || target.screen === 'settings') return;
    if (!target.projectId) {
      setSelectedProject(null);
      return;
    }
    if (selectedProject()?.id === target.projectId) return;
    try {
      const proj = await flowAPI.get<Project>(`/v1/projects/${encodeURIComponent(target.projectId)}`);
      // A later navigation (e.g. Back pressed again) wins over this one.
      if (seq === applySeq) setSelectedProject(proj);
    } catch {
      // Non-fatal if project is missing or caller is unauthorized.
    }
  }

  /** Applies a change made inside the issue queue and reflects it in the URL. */
  function navigateQueue(change: QueueNavigation, mode: 'push' | 'replace') {
    applySeq++;
    if (change.filters) setQueueFilters(change.filters);
    if (change.drawerItemId !== undefined) setDrawerItemId(change.drawerItemId);
    syncUrl(mode);
  }

  /** Opens an item's full detail page from the queue. */
  function openDetailFromQueue(id: string, entry?: SearchEntry) {
    applySeq++;
    setDetailFrom(screen());
    setDrawerItemId(null);
    setBoard(false);
    if (entry) setSelectedInstanceId(entry.instanceId);
    openWorkItem(id);
    setScreen('work-items');
    syncUrl('push');
  }

  const boardHref = (instanceId: string) => formatFlowRoute(base(), { screen: 'work-items', board: true, instanceId });

  /** Opens the board of an instance, whatever project is selected. */
  function openBoard(instanceId: string, mode: 'push' | 'replace' = 'push') {
    const target: FlowNavigationTarget = { screen: 'work-items', board: true, instanceId };
    setDetailFrom('work-items');
    void applyTarget(target);
    syncUrl(mode, target);
  }

  /** "Board" in the issue queue: the filtered workflow's, else all boards. */
  function openBoardFromQueue() {
    const id = queueFilters().instance_id;
    if (id && !id.includes(',')) return openBoard(id);
    const target: FlowNavigationTarget = { screen: 'boards' };
    void applyTarget(target);
    syncUrl('push', target);
  }

  /** Leaves the detail view for the screen it was opened from. */
  function backFromDetail() {
    openWorkItem(null);
    if (detailFrom() === 'inbox') setScreen('inbox');
    setDetailFrom('work-items');
    syncUrl('push');
  }
  const detailBackHref = () =>
    detailFrom() === 'inbox'
      ? `${base()}/inbox`
      : formatFlowRoute(base(), board() ? { screen: 'work-items', board: true, instanceId: selectedInstanceId() ?? undefined } : { screen: 'work-items' });
  const detailBackLabel = () => (detailFrom() === 'inbox' ? 'Action Queue' : board() ? 'Board' : 'All Issues');
  // A board belongs to "Boards", although its route is under /work-items. So does sharing one.
  const navScreen = (): Screen => (screen() === 'share' || (screen() === 'work-items' && board()) ? 'boards' : screen());
  const queueShown = () => screen() === 'inbox' || (screen() === 'work-items' && !board() && !selectedWorkItemId());

  onSettled(() => {
    void applyTarget(parseFlowRoute(props.route ?? `${window.location.pathname}${window.location.search}`));
    stripJumpParams();

    const onDeepLink = (ev: Event) => {
      const detail = (ev as CustomEvent<DeepLinkDetail>).detail;
      void applyTarget(parseDeepLinkEvent(detail));
      stripJumpParams();
    };
    const onPopState = () => {
      void applyTarget(parseFlowRoute(`${window.location.pathname}${window.location.search}`));
    };
    window.addEventListener('workfort:deep-link', onDeepLink);
    window.addEventListener('popstate', onPopState);
    return () => {
      window.removeEventListener('workfort:deep-link', onDeepLink);
      window.removeEventListener('popstate', onPopState);
    };
  });

  function navigate(to: Screen) {
    applySeq++;
    setScreen(to);
    if (to === 'work-items') {
      openWorkItem(null);
      setBoard(false);
      // From a project, the issue list starts filtered to it.
      const p = selectedProject()?.id;
      setQueueFilters(p ? { project_id: p } : {});
      setDrawerItemId(null);
    }
    if (to === 'inbox') {
      openWorkItem(null);
      setBoard(false);
      setQueueFilters({});
      setDrawerItemId(null);
    }
    if (to === 'projects') setWizard(null);
    if (to === 'boards') {
      setBoardQuery('');
      setSetupTemplate(null);
    }
    if (to === 'milestones') resetMilestones();
    syncUrl('push');
  }

  const access = createSectionAccess(() => selectedProject()?.id);
  const sections = createMemo(() => NAV.filter((n) => !n.gated || access[n.gated]()));
  const navLink = (n: NavEntry) => (
    <a
      href={`${base()}/${n.path}`}
      data-nav={n.screen}
      aria-current={navScreen() === n.screen ? 'page' : undefined}
      onClick={(e: MouseEvent) => {
        if (!isPlainClick(e)) return;
        e.preventDefault();
        navigate(n.screen);
      }}
    >
      <Icon path={n.icon} />
      {n.label}
      <Show when={n.screen === 'inbox' && badgeCount(summary()) > 0}>
        {' '}
        <void-badge size="sm" color="error" data-count="nav" style={{ 'margin-inline-start': 'auto' }}>{badgeCount(summary())}</void-badge>
      </Show>
    </a>
  );

  return (
    <void-shell nav="side">
      <void-sidebar aria-label="Workflows navigation">
        <void-brand>
          <Icon path={FLOW_ICON} />
          Workflows
        </void-brand>
        <void-nav-links>
          <For each={sections()}>{navLink}</For>
        </void-nav-links>
      </void-sidebar>

      {/* Not a <main>: the host page has one around every app. */}
      <div data-page="" style={{ flex: '1 1 auto', 'min-inline-size': '0', 'align-self': 'stretch', '--void-gutter': GUTTER }}>
        <void-page width="full">
          <Show when={!props.connected}>
            <void-banner color="warning">
              <void-banner-description>Workflows service unreachable</void-banner-description>
            </void-banner>
          </Show>

          <Show when={screen() === 'projects' && wizard()}>
            {(w) => (
              <ProjectWizard
                fort={props.fort}
                runId={w().runId}
                onRun={(runId) => { setWizard({ runId }); syncUrl('replace'); }}
                onBack={() => { setWizard(null); setSelectedProject(null); syncUrl('push'); }}
                onOpenBoard={openBoard}
              />
            )}
          </Show>

          <Show when={screen() === 'projects' && !wizard()}>
            <Show
              when={selectedProject()}
              fallback={
                <>
                  <void-page-head>
                    <h1>Projects</h1>
                    <void-actions>
                      <void-button variant="filled" onClick={() => { setWizard({}); syncUrl('push'); }}>New project</void-button>
                    </void-actions>
                  </void-page-head>
                  <ProjectList onSelect={(p) => { setSelectedProject(p); syncUrl('push'); }} />
                </>
              }
            >
              <ProjectDetail
                project={selectedProject()!}
                onBack={() => { setSelectedProject(null); syncUrl('push'); }}
                backHref={`${base()}/projects`}
                onUpdated={(p) => setSelectedProject(p)}
                onDeleted={() => { setSelectedProject(null); syncUrl('replace'); }}
              />
            </Show>
          </Show>

          <Show when={queueShown()}>
            <ActionQueue
              mode={screen() === 'inbox' ? 'needs' : 'all'}
              filters={queueFilters()}
              drawerItemId={drawerItemId()}
              onNavigate={navigateQueue}
              onSummaryChanged={() => void refetchSummary()}
              itemHref={(id, projectId) => formatFlowRoute(base(), { screen: 'work-items', workItemId: id, projectId })}
              onOpenDetail={openDetailFromQueue}
              onOpenBoard={openBoardFromQueue}
            />
          </Show>

          <Show when={screen() === 'boards'}>
            <Show
              when={setupTemplate()}
              keyed
              fallback={
                <BoardsView
                  query={boardQuery()}
                  onQueryChange={(q) => { setBoardQuery(q); syncUrl('replace'); }}
                  boardHref={boardHref}
                  onOpenBoard={(id) => openBoard(id)}
                />
              }
            >
              {(id) => (
                <TemplateSetup
                  templateId={id}
                  fort={props.fort}
                  boardsHref={`${base()}/boards`}
                  onLeave={() => navigate('boards')}
                  // Back doesn't lead to the form again, which would start a second board.
                  onStarted={(instanceId) => openBoard(instanceId, 'replace')}
                />
              )}
            </Show>
          </Show>

          <Show when={screen() === 'share' ? shareTemplate() : undefined} keyed>
            {(templateId) => (
              <ShareView
                templateId={templateId}
                instanceId={share().instanceId}
                page={share().sharePage}
                text={share().shareText}
                backHref={`${base()}/boards`}
                onBack={() => navigate('boards')}
                pageHref={(page, text) => formatFlowRoute(base(), { screen: 'share', ...share(), sharePage: page, shareText: text })}
                onPage={(page, text) => { applySeq++; setShare((s) => ({ ...s, sharePage: page, shareText: text })); syncUrl('push'); }}
              />
            )}
          </Show>

          <Show when={screen() === 'work-items' && (board() || selectedWorkItemId())}>
            <Show
              when={selectedWorkItemId()}
              keyed
              fallback={
                <Workspace
                  projectId={selectedProject()?.id ?? null}
                  projectName={selectedProject()?.name}
                  instanceId={selectedInstanceId()}
                  onInstanceChange={(id) => { setSelectedInstanceId(id); syncUrl('replace'); }}
                  itemHref={itemHref}
                  onOpenItem={openFromBoard}
                />
              }
            >
              {(id) => (
                <WorkItemDetail
                  itemId={id}
                  initial={selectedWorkItem()}
                  onBack={backFromDetail}
                  backHref={detailBackHref()}
                  backLabel={detailBackLabel()}
                  boardHref={boardHref}
                  onOpenBoard={openBoard}
                  itemHref={(id) => itemHref({ id })}
                  onOpenItem={(id) => { openWorkItem(id); syncUrl('push'); }}
                  onChanged={(wi) => { setSelectedWorkItem(wi); void refetchSummary(); }}
                />
              )}
            </Show>
          </Show>

          <Show when={screen() === 'milestones'}>
            <Show when={milestoneTarget()} keyed>
              {(t) => (
                <MilestonesView
                  scope={t.scope ?? projectScope()}
                  milestoneId={t.id}
                  itemHref={itemHref}
                  onScopeChange={(scope) => {
                    setMilestoneView({ scope, id: null });
                    syncUrl('replace');
                  }}
                  milestoneHref={(m) => `${base()}/milestones/${encodeURIComponent(m.id)}`}
                  onMilestoneOpen={(m) => {
                    setMilestoneView({ scope: { scope_type: m.scope_type, scope_id: m.scope_id }, id: m.id });
                    syncUrl('push');
                  }}
                  onOpenItem={(wi: WorkItem) => {
                    setSelectedInstanceId(wi.instance_id);
                    setBoard(true);
                    setDetailFrom('work-items');
                    openWorkItem(wi.id, wi);
                    setScreen('work-items');
                    syncUrl('push');
                  }}
                />
              )}
            </Show>
          </Show>

          <Show when={screen() === 'agents'}>
            <AgentPoolView />
          </Show>

          <Show when={screen() === 'audit'}>
            <AuditLogView project={selectedProject()} />
          </Show>

          <Show when={screen() === 'settings'}>
            <SettingsView onBadgeWindowSaved={() => void refetchSummary()} />
          </Show>
        </void-page>
      </div>
    </void-shell>
  );
}
