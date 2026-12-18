// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, onSettled, Show } from 'solid-js';
import { flowAPI } from '../client';
import { parseDeepLinkEvent, parseFlowRoute, type DeepLinkDetail, type FlowNavigationTarget, type Screen } from '../lib/deeplink';
import { createProjectsStore, type Project } from '../stores/projects';
import { createVocabulariesStore } from '../stores/vocabularies';
import type { WorkItem } from '../stores/work-items';
import type { Instance } from '../stores/instances';
import { AgentPoolView } from './agent-pool-view';
import { AuditLogView } from './audit-log-view';
import { MilestonesView, type MilestoneScope } from './milestones-view';
import { ProjectCreateDialog } from './project-create-dialog';
import { ProjectDetail } from './project-detail';
import { ProjectList } from './project-list';
import { WorkItemDetail } from './work-item-detail';
import { Workspace } from './workspace';

const NAV: { screen: Screen; label: string; path: string }[] = [
  { screen: 'projects', label: 'Projects', path: 'projects' },
  { screen: 'work-items', label: 'Work Items', path: 'work-items' },
  { screen: 'milestones', label: 'Milestones', path: 'milestones' },
  { screen: 'agents', label: 'Agents', path: 'agents' },
  { screen: 'audit', label: 'Audit', path: 'audit' },
];

export function AppShell(props: { connected: boolean; route?: string; fort?: string }) {
  const [screen, setScreen] = createSignal<Screen>('projects');
  const [selectedProject, setSelectedProject] = createSignal<Project | null>(null);
  const [selectedWorkItemId, setSelectedWorkItemId] = createSignal<string | null>(null);
  const [selectedWorkItem, setSelectedWorkItem] = createSignal<WorkItem | null>(null);
  const [selectedInstanceId, setSelectedInstanceId] = createSignal<string | null>(null);
  const [milestoneTarget, setMilestoneTarget] = createSignal<{ scope: MilestoneScope | null; id: string | null; seq: number }>({ scope: null, id: null, seq: 0 });

  function openWorkItem(id: string | null, item?: WorkItem | null) {
    setSelectedWorkItemId(id);
    setSelectedWorkItem(item ?? null);
  }
  const [createOpen, setCreateOpen] = createSignal(false);

  const { reload: reloadProjects, createProject } = createProjectsStore();
  const { vocabularies } = createVocabulariesStore();

  async function applyTarget(target: FlowNavigationTarget | null) {
    if (!target) return;
    setScreen(target.screen);
    if (target.screen === 'projects' && !target.projectId) {
      setSelectedProject(null);
      openWorkItem(null);
      return;
    }
    if (target.screen === 'milestones') {
      const scope = target.scopeType && target.scopeId ? { scope_type: target.scopeType, scope_id: target.scopeId } : null;
      setMilestoneTarget((t) => ({ scope, id: target.milestoneId ?? null, seq: t.seq + 1 }));
    }
    if (target.instanceId) setSelectedInstanceId(target.instanceId);
    if (target.workItemId) {
      // The detail view loads the item itself; open it immediately.
      openWorkItem(target.workItemId);
    } else if (target.screen === 'work-items') {
      openWorkItem(null);
    }
    if (target.projectId) {
      try {
        const proj = await flowAPI.get<Project>(`/v1/projects/${encodeURIComponent(target.projectId)}`);
        setSelectedProject(proj);
      } catch {
        // Non-fatal if project is missing or caller is unauthorized.
      }
    }
  }

  onSettled(() => {
    void applyTarget(parseFlowRoute(props.route));

    const onDeepLink = (ev: Event) => {
      const detail = (ev as CustomEvent<DeepLinkDetail>).detail;
      void applyTarget(parseDeepLinkEvent(detail));
    };
    window.addEventListener('workfort:deep-link', onDeepLink);
    return () => window.removeEventListener('workfort:deep-link', onDeepLink);
  });

  const base = () => `${props.fort ? `/forts/${encodeURIComponent(props.fort)}` : ''}/flow`;
  const itemHref = (wi: WorkItem) => `${base()}/work-items/${encodeURIComponent(wi.id)}`;

  return (
    <>
      <void-nav-bar aria-label="Flow navigation">
        <void-nav-links>
          <For each={NAV}>
            {(n) => (
              <a
                href={`${base()}/${n.path}`}
                data-nav={n.screen}
                aria-current={screen() === n.screen ? 'page' : undefined}
                onClick={(e: MouseEvent) => {
                  if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
                  e.preventDefault();
                  setScreen(n.screen);
                }}
              >
                {n.label}
              </a>
            )}
          </For>
        </void-nav-links>
      </void-nav-bar>

      <void-page width="wide">
        <Show when={!props.connected}>
          <void-banner color="warning">
            <void-banner-description>Flow service unreachable</void-banner-description>
          </void-banner>
        </Show>

        <Show when={screen() === 'projects'}>
          <Show
            when={selectedProject()}
            fallback={
              <>
                <void-page-head>
                  <h1>Projects</h1>
                  <void-actions>
                    <void-button variant="filled" onClick={() => setCreateOpen(true)}>New Project</void-button>
                  </void-actions>
                </void-page-head>
                <ProjectList onSelect={(p) => setSelectedProject(p)} />
                <ProjectCreateDialog
                  open={createOpen()}
                  vocabularies={vocabularies() ?? []}
                  onSubmit={async (body) => {
                    await createProject(body);
                    setCreateOpen(false);
                  }}
                  onClose={() => setCreateOpen(false)}
                />
              </>
            }
          >
            <ProjectDetail
              project={selectedProject()!}
              onBack={() => setSelectedProject(null)}
              backHref={`${base()}/projects`}
              onUpdated={(p) => { setSelectedProject(p); reloadProjects(); }}
              onDeleted={() => { setSelectedProject(null); reloadProjects(); }}
            />
          </Show>
        </Show>

        <Show when={screen() === 'work-items'}>
          <Show
            when={selectedWorkItemId()}
            keyed
            fallback={
              <Workspace
                projectId={selectedProject()?.id ?? null}
                projectName={selectedProject()?.name}
                instanceId={selectedInstanceId()}
                onInstanceChange={setSelectedInstanceId}
                itemHref={itemHref}
                onOpenItem={(wi: WorkItem, inst: Instance) => {
                  setSelectedInstanceId(inst.id);
                  openWorkItem(wi.id, wi);
                }}
              />
            }
          >
            {(id) => (
              <WorkItemDetail
                itemId={id}
                initial={selectedWorkItem()}
                onBack={() => openWorkItem(null)}
                backHref={`${base()}/work-items`}
                onChanged={(wi) => setSelectedWorkItem(wi)}
              />
            )}
          </Show>
        </Show>

        <Show when={screen() === 'milestones'}>
          <Show when={milestoneTarget()} keyed>
            {(t) => (
              <MilestonesView
                scope={t.scope ?? (selectedProject() ? { scope_type: 'project', scope_id: selectedProject()!.id } : null)}
                milestoneId={t.id}
                itemHref={itemHref}
                onOpenItem={(wi: WorkItem) => {
                  setSelectedInstanceId(wi.instance_id);
                  openWorkItem(wi.id, wi);
                  setScreen('work-items');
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
      </void-page>
    </>
  );
}
