// SPDX-License-Identifier: Apache-2.0
// Shared workflow workspace: instance picker, view switcher (pluggable
// registry), search/filter, quick-create, and the active view. Editing is
// delegated to the shared detail view via `onOpenItem`.
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { Dynamic } from '@solidjs/web';
import { usePrincipals } from './assignee-picker';
import { BoardOverview } from './board-overview';
import { ViewShell } from './primitives/view-shell';
import { QuickCreateDialog } from './quick-create-dialog';
import { defaultViewRegistry } from './views/registry';
import { eventValue, listen } from '../lib/events';
import { matchesQuery } from '../lib/item-columns';
import { tagsInUse } from '../lib/tags';
import { compareRank } from '../lib/planning';
import { createResource } from '../lib/resource';
import { mergeUIConfig, parseUIConfig, resolveView } from '../lib/ui-config';
import type { ViewRegistry } from '../lib/view-registry';
import { boardsAPI } from '../stores/boards';
import { fetchInstances, type Instance } from '../stores/instances';
import { fetchInstanceMilestones } from '../stores/milestones';
import { assigneeLabel } from '../stores/principals';
import { fetchTemplate, orderedSteps } from '../stores/templates';
import { PRIORITIES, workItemPath, workItemsAPI, type CreateWorkItemBody, type PlacementBody, type WorkItem } from '../stores/work-items';

interface Props {
  projectId?: string | null;
  projectName?: string;
  instanceId?: string | null;
  registry?: ViewRegistry;
  onOpenItem: (item: WorkItem, instance: Instance) => void;
  /** Opens an item of any board by ID, coming from `instance`'s board. */
  onOpenItemId: (id: string, instance: Instance) => void;
  /** Link target of an item (open in a new tab). */
  itemHref?: (item: Pick<WorkItem, 'id'>) => string;
  onInstanceChange?: (instanceId: string) => void;
}

const VIEW_PREF_PREFIX = 'flow.workspace.view.';
const SCOPE_PREF_PREFIX = 'flow.workspace.scope.';

function readPref(key: string): string | null {
  try {
    return globalThis.localStorage?.getItem(key) ?? null;
  } catch {
    return null;
  }
}

function writePref(key: string, value: string) {
  try {
    globalThis.localStorage?.setItem(key, value);
  } catch {
    // Storage may be unavailable (privacy mode); the toggle still applies for this session.
  }
}

const readViewPref = (instanceId: string) => readPref(VIEW_PREF_PREFIX + instanceId);
const writeViewPref = (instanceId: string, view: string) => writePref(VIEW_PREF_PREFIX + instanceId, view);

export function Workspace(props: Props) {
  const registry = () => props.registry ?? defaultViewRegistry;

  const [instances] = createResource(() => ({ project: props.projectId ?? null }), (src) => fetchInstances(src.project));
  // Seeded from (and following) later instance requests, e.g. a deep link
  // with ?instance_id=; local picks override it until the next request.
  const [selectedId, setSelectedId] = createSignal<string | null>((prev) => props.instanceId ?? prev ?? null);

  // A requested instance (by ID or key) is shown or reported missing, never
  // replaced by another; without one, the first active instance is shown.
  createEffect(
    () => instances(),
    (list) => {
      if (!list) return;
      const current = untrack(selectedId);
      if (current && list.some((i) => i.id === current)) return;
      const byKey = list.find((i) => !!current && i.key === current);
      if (byKey) setSelectedId(byKey.id);
      if (byKey || (current && current === untrack(() => props.instanceId))) return;
      const pick = list.find((i) => i.status === 'active') ?? list[0];
      setSelectedId(pick?.id ?? null);
    }
  );

  const instance = createMemo(() => instances()?.find((i) => i.id === selectedId()) ?? null);
  const missing = () => !!instances() && !!selectedId() && !instance();
  const [summary, { refetch: refetchSummary }] = createResource(() => instance()?.id, boardsAPI.get);
  // The previous board's summary stays until the next one has loaded.
  const board = () => (summary()?.instance_id === instance()?.id ? summary() : undefined);
  const blocked = createMemo(() => new Set((board()?.overview?.blocked ?? []).map((i) => i.id)));
  const principals = usePrincipals();
  const ownerName = (id: string) => assigneeLabel(principals()?.principals, id);
  const projectLabel = () => board()?.project_name ?? props.projectName;
  const [template] = createResource(() => instance()?.template_id, fetchTemplate);
  const [items, { mutate: mutateItems, refetch: refetchItems }] = createResource(
    () => instance()?.id,
    (id) => workItemsAPI.listByInstance(id, { include_icebox: true })
  );
  const [milestones, { refetch: refetchMilestones }] = createResource(
    () => instance() ?? undefined,
    (inst) => fetchInstanceMilestones(inst)
  );
  const activeMilestones = createMemo(() => (milestones() ?? []).filter((m) => m.status === 'active'));

  // Board scope: active milestones (default) or everything; remembered per instance.
  const [scope, setScope] = createSignal<'active' | 'all'>(() => {
    const id = selectedId();
    return id && readPref(SCOPE_PREF_PREFIX + id) === 'all' ? 'all' : 'active';
  });
  function chooseScope(next: 'active' | 'all') {
    setScope(next);
    const inst = selectedId();
    if (inst) writePref(SCOPE_PREF_PREFIX + inst, next);
  }

  async function place(item: WorkItem, body: PlacementBody) {
    const next = await workItemsAPI.place(item.id, body);
    mutateItems((prev) => (prev ?? []).map((i) => (i.id === next.id ? { ...next, horizon: undefined } : i)));
    await refetchItems();
  }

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
  // Items must have all of the picked tags.
  const [tags, setTags] = createSignal<string[]>([]);
  const tagOptions = createMemo(() => tagsInUse(items() ?? []).filter((t) => !tags().includes(t)));
  const filtered = createMemo(() =>
    (items() ?? []).filter(
      (i) => matchesQuery(i, query()) && (!priority() || i.priority === priority()) && tags().every((t) => i.tags?.includes(t))
    )
  );

  const [createOpen, setCreateOpen] = createSignal(false);
  async function createItem(body: CreateWorkItemBody) {
    const inst = instance();
    if (!inst) return;
    const created = await workItemsAPI.create(inst.id, body);
    mutateItems((prev) => [...(prev ?? []), created]);
    setCreateOpen(false);
    void refetchItems();
    void refetchMilestones();
    void refetchSummary();
  }

  function selectInstance(id: string) {
    setSelectedId(id);
    setTags([]);
    props.onInstanceChange?.(id);
  }

  return (
    <ViewShell
      title={<>{instance()?.name ?? 'Board'}</>}
      summary={
        <>
          <Show when={projectLabel()}>
            <p data-testid="board-project">{projectLabel()}</p>
          </Show>
          <Show when={board()}>
            {(b) => (
              <BoardOverview
                board={b()}
                ownerName={ownerName}
                itemHref={(i) => props.itemHref?.(i) ?? workItemPath(i.id)}
                onOpenItem={(id) => props.onOpenItemId(id, instance()!)}
              />
            )}
          </Show>
        </>
      }
      views={viewOptions()}
      activeView={activeView()}
      onViewChange={chooseView}
      query={query()}
      onQueryChange={setQuery}
      searchPlaceholder="Search items…"
      controls={
        <>
          <void-select size="sm" aria-label="Workflow instance">
            <select
              value={selectedId() ?? ''}
              disabled={!instances() || instances()!.length === 0}
              onChange={(e: Event) => selectInstance((e.target as HTMLSelectElement).value)}
            >
              <Show when={missing()}>
                <option value={selectedId()!} selected disabled>Choose a board</option>
              </Show>
              <For each={instances() ?? []}>
                {(i) => (
                  <option value={i.id} selected={i.id === selectedId()}>
                    {i.name}{i.status !== 'active' ? ` (${i.status})` : ''}
                  </option>
                )}
              </For>
            </select>
          </void-select>
          <void-select size="sm" aria-label="Priority filter">
            <select value={priority()} onChange={(e: Event) => setPriority((e.target as HTMLSelectElement).value)}>
              <option value="">All priorities</option>
              <For each={PRIORITIES}>{(p) => <option value={p}>{p}</option>}</For>
            </select>
          </void-select>
          <Show when={tagOptions().length > 0}>
            <void-select size="sm" aria-label="Tag filter">
              <select
                data-filter="tag"
                onChange={(e: Event) => {
                  const select = e.target as HTMLSelectElement;
                  const tag = select.value;
                  select.value = '';
                  if (tag) setTags((prev) => [...prev, tag]);
                }}
              >
                <option value="">{tags().length > 0 ? 'Add a tag' : 'All tags'}</option>
                <For each={tagOptions()}>{(t) => <option value={t}>{t}</option>}</For>
              </select>
            </void-select>
          </Show>
          <For each={tags()}>
            {(tag) => (
              <void-tag
                removable
                size="sm"
                color="info"
                data-chip={tag}
                ref={listen('void-remove', (e: Event) => {
                  // Solid owns the chip list.
                  e.preventDefault();
                  setTags((prev) => prev.filter((t) => t !== tag));
                })}
              >
                {tag}
              </void-tag>
            )}
          </For>
          <Show when={activeView() === 'kanban' && activeMilestones().length > 0}>
            <void-segmented-control
              size="sm"
              aria-label="Board scope"
              value={scope()}
              ref={listen('void-change', (e: Event) => {
                const v = eventValue(e);
                if (v === 'active' || v === 'all') chooseScope(v);
              })}
            >
              <void-segmented-control-item value="active" data-scope="active">Active milestones</void-segmented-control-item>
              <void-segmented-control-item value="all" data-scope="all">All</void-segmented-control-item>
            </void-segmented-control>
          </Show>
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
      <Show when={missing() && instances()!.length > 0}>
        <void-empty bordered size="sm" data-testid="board-missing">
          <h3>Board not found</h3>
          <p>It does not exist or you may not read it. Choose another one from the list.</p>
        </void-empty>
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
          name={instance()!.name}
          template={template()!}
          steps={steps()}
          transitions={template()!.transitions ?? []}
          items={filtered()}
          config={config()}
          openItem={(item: WorkItem) => props.onOpenItem(item, instance()!)}
          itemHref={props.itemHref}
          planning={{ milestones: milestones() ?? [], scope: scope(), place }}
          blocked={blocked()}
          ownerName={ownerName}
        />
      </Show>
      <QuickCreateDialog
        open={createOpen()}
        instanceName={instance()?.name}
        hints={config().field_hints}
        milestones={milestones() ?? []}
        firstItemOf={(milestoneId, bucket) =>
          (items() ?? []).filter((i) => (bucket === 'icebox' ? i.bucket === 'icebox' : i.bucket !== 'icebox' && (i.milestone_id ?? '') === milestoneId))
            .sort(compareRank)[0]?.id
        }
        onSubmit={createItem}
        onClose={() => setCreateOpen(false)}
      />
    </ViewShell>
  );
}
