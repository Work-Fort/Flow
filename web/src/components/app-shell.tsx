// SPDX-License-Identifier: Apache-2.0
import { createSignal, onSettled, Show } from 'solid-js';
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
import '../styles/app.css';

export function AppShell(props: { connected: boolean; route?: string }) {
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

  return (
    <div class="flow-shell">
      <Show when={!props.connected}>
        <void-banner color="warning">
          <void-banner-description>Flow service unreachable</void-banner-description>
        </void-banner>
      </Show>

      <nav class="flow-nav" aria-label="Flow navigation">
        <void-button variant={screen() === 'projects' ? 'filled' : 'outline'} onClick={() => setScreen('projects')}>
          Projects
        </void-button>
        <void-button variant={screen() === 'work-items' ? 'filled' : 'outline'} onClick={() => setScreen('work-items')}>
          Work Items
        </void-button>
        <void-button variant={screen() === 'milestones' ? 'filled' : 'outline'} data-nav="milestones" onClick={() => setScreen('milestones')}>
          Milestones
        </void-button>
        <void-button variant={screen() === 'agents' ? 'filled' : 'outline'} onClick={() => setScreen('agents')}>
          Agents
        </void-button>
        <void-button variant={screen() === 'audit' ? 'filled' : 'outline'} onClick={() => setScreen('audit')}>
          Audit
        </void-button>
      </nav>

      <main>
        <Show when={screen() === 'projects'}>
          <Show
            when={selectedProject()}
            fallback={
              <div>
                <div class="flow-header">
                  <h1 style="margin: 0;">Projects</h1>
                  <void-button variant="filled" onClick={() => setCreateOpen(true)}>New Project</void-button>
                </div>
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
              </div>
            }
          >
            <div>
              <void-button variant="ghost" onClick={() => setSelectedProject(null)}>
                ← Projects
              </void-button>
              <ProjectDetail
                project={selectedProject()!}
                onUpdated={(p) => { setSelectedProject(p); reloadProjects(); }}
                onDeleted={() => { setSelectedProject(null); reloadProjects(); }}
              />
            </div>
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
      </main>
    </div>
  );
}
