// SPDX-License-Identifier: Apache-2.0
// Shared workflow workspace: instance picker, view switcher (pluggable
// registry), search/filter, quick-create, and the active view. Editing is
// delegated to the shared detail view via `onOpenItem`.
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { Dynamic } from '@solidjs/web';
import { ViewShell } from './primitives/view-shell';
import { QuickCreateDialog } from './quick-create-dialog';
import { defaultViewRegistry } from './views/registry';
import { matchesQuery } from '../lib/item-columns';
import { createResource } from '../lib/resource';
import { mergeUIConfig, parseUIConfig, resolveView } from '../lib/ui-config';
import type { ViewRegistry } from '../lib/view-registry';
import { fetchInstances, type Instance } from '../stores/instances';
import { fetchTemplate, orderedSteps } from '../stores/templates';
import { PRIORITIES, workItemsAPI, type CreateWorkItemBody, type WorkItem } from '../stores/work-items';

interface Props {
  projectId?: string | null;
  projectName?: string;
  instanceId?: string | null;
  registry?: ViewRegistry;
  onOpenItem: (item: WorkItem, instance: Instance) => void;
  onInstanceChange?: (instanceId: string) => void;
}

const VIEW_PREF_PREFIX = 'flow.workspace.view.';

function readViewPref(instanceId: string): string | null {
  try {
    return globalThis.localStorage?.getItem(VIEW_PREF_PREFIX + instanceId) ?? null;
  } catch {
    return null;
  }
}

function writeViewPref(instanceId: string, view: string) {
  try {
    globalThis.localStorage?.setItem(VIEW_PREF_PREFIX + instanceId, view);
  } catch {
    // Storage may be unavailable (privacy mode); the toggle still applies for this session.
  }
}

export function Workspace(props: Props) {
  const registry = () => props.registry ?? defaultViewRegistry;

  const [instances] = createResource(() => ({ project: props.projectId ?? null }), (src) => fetchInstances(src.project));
  // Seeded from (and following) later instance requests, e.g. a deep link
  // with ?instance_id=; local picks override it until the next request.
  const [selectedId, setSelectedId] = createSignal<string | null>((prev) => props.instanceId ?? prev ?? null);

  // Default to the requested instance, else the first active one.
  createEffect(
    () => instances(),
    (list) => {
      if (!list) return;
      const current = untrack(selectedId);
      if (current && list.some((i) => i.id === current)) return;
      const pick = list.find((i) => i.status === 'active') ?? list[0];
      setSelectedId(pick?.id ?? null);
    }
  );

  const instance = createMemo(() => instances()?.find((i) => i.id === selectedId()) ?? null);
  const [template] = createResource(() => instance()?.template_id, fetchTemplate);
  const [items, { mutate: mutateItems, refetch: refetchItems }] = createResource(
    () => instance()?.id,
    (id) => workItemsAPI.listByInstance(id)
  );

  const steps = createMemo(() => orderedSteps(template()));
  const instanceConfig = createMemo(() => parseUIConfig(instance()?.ui_config));
  const templateConfig = createMemo(() => parseUIConfig(template()?.ui_config));
  const config = createMemo(() => mergeUIConfig(instanceConfig(), templateConfig()));

  // Re-derived from the stored preference whenever the instance changes.
  const [userView, setUserView] = createSignal<string | null>(() => {
    const id = selectedId();
    return id ? readViewPref(id) : null;
  });

  const activeView = createMemo(() =>
    resolveView({
      userChoice: userView(),
      instance: instanceConfig(),
      template: templateConfig(),
      stepCount: steps().length,
      isRegistered: (id) => registry().has(id),
    })
  );
  const viewOptions = createMemo(() => {
    const avail = registry().available(config().views);
    const opts = avail.map((v) => ({ id: v.id, label: v.label }));
    if (!opts.some((o) => o.id === activeView())) {
      const def = registry().get(activeView());
      if (def) opts.push({ id: def.id, label: def.label });
    }
    return opts;
  });

  function chooseView(id: string) {
    setUserView(id);
    const inst = selectedId();
    if (inst) writeViewPref(inst, id);
  }

  const [query, setQuery] = createSignal('');
  const [priority, setPriority] = createSignal('');
  const filtered = createMemo(() =>
    (items() ?? []).filter((i) => matchesQuery(i, query()) && (!priority() || i.priority === priority()))
  );

  const [createOpen, setCreateOpen] = createSignal(false);
  async function createItem(body: CreateWorkItemBody) {
    const inst = instance();
    if (!inst) return;
    const created = await workItemsAPI.create(inst.id, body);
    mutateItems((prev) => [...(prev ?? []), created]);
    setCreateOpen(false);
    void refetchItems();
  }

  function selectInstance(id: string) {
    setSelectedId(id);
    props.onInstanceChange?.(id);
  }

  return (
    <ViewShell
      title={<>Work Items{props.projectName ? ` — ${props.projectName}` : ''}</>}
      views={viewOptions()}
      activeView={activeView()}
      onViewChange={chooseView}
      query={query()}
      onQueryChange={setQuery}
      searchPlaceholder="Search items…"
      controls={
        <>
          <select
            class="flow-select"
            aria-label="Workflow instance"
            value={selectedId() ?? ''}
            disabled={!instances() || instances()!.length === 0}
            onChange={(e: Event) => selectInstance((e.target as HTMLSelectElement).value)}
          >
            <For each={instances() ?? []}>
              {(i) => (
                <option value={i.id} selected={i.id === selectedId()}>
                  {i.name}{i.status !== 'active' ? ` (${i.status})` : ''}
                </option>
              )}
            </For>
          </select>
          <select
            class="flow-select"
            aria-label="Priority filter"
            value={priority()}
            onChange={(e: Event) => setPriority((e.target as HTMLSelectElement).value)}
          >
            <option value="">All priorities</option>
            <For each={PRIORITIES}>{(p) => <option value={p}>{p}</option>}</For>
          </select>
        </>
      }
      actions={
        <void-button variant="filled" data-action="new-item" disabled={!instance()} onClick={() => setCreateOpen(true)}>
          New Item
        </void-button>
      }
    >
      <Show when={instances.error || template.error || items.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load workflow data</void-banner-description>
        </void-banner>
      </Show>
      <Show when={instances() && instances()!.length === 0}>
        <void-empty bordered size="sm">
          <h3>No workflows</h3>
          <p>{props.projectId ? 'This project has no workflow instances yet.' : 'No workflow instances exist yet.'}</p>
        </void-empty>
      </Show>
      <Show when={instances.loading || template.loading || (items.loading && !items())}>
        <void-stack gap="tight">
          <void-skeleton shape="text" />
          <void-skeleton shape="text" />
        </void-stack>
      </Show>
      <Show when={template() && items() && instance()}>
        <Dynamic
          component={registry().get(activeView())?.component ?? registry().get('list')?.component}
          template={template()!}
          steps={steps()}
          transitions={template()!.transitions ?? []}
          items={filtered()}
          config={config()}
          openItem={(item: WorkItem) => props.onOpenItem(item, instance()!)}
        />
      </Show>
      <QuickCreateDialog
        open={createOpen()}
        instanceName={instance()?.name}
        hints={config().field_hints}
        onSubmit={createItem}
        onClose={() => setCreateOpen(false)}
      />
    </ViewShell>
  );
}
