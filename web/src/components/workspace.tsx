// SPDX-License-Identifier: Apache-2.0
// Shared workflow workspace: instance picker, view switcher (pluggable
// registry), search/filter, quick-create, and the active view. Editing is
// delegated to the shared detail view via `onOpenItem`.
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { Dynamic } from '@solidjs/web';
import { usePrincipals } from './assignee-picker';
import { BoardOverview } from './board-overview';
import { FilterChips, FilterPopover, type Chip } from './primitives/filter-popover';
import { ViewShell } from './primitives/view-shell';
import { QuickCreateDialog } from './quick-create-dialog';
import { defaultViewRegistry } from './views/registry';
import { matchesQuery } from '../lib/item-columns';
import { tagsInUse } from '../lib/tags';
import { compareRank } from '../lib/planning';
import { createResource } from '../lib/resource';
import { mergeUIConfig, parseUIConfig, resolveView } from '../lib/ui-config';
import type { ViewRegistry } from '../lib/view-registry';
import { boardsAPI } from '../stores/boards';
import { fetchInstances, type Instance } from '../stores/instances';
import { fetchInstanceMilestones, milestoneLabel } from '../stores/milestones';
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
  // One of the active milestones, while the board shows only those.
  const [milestoneId, setMilestoneId] = createSignal('');
  const scoped = () => activeView() === 'kanban' && activeMilestones().length > 0;
  const pickedMilestone = () => (scoped() && scope() === 'active' ? activeMilestones().find((m) => m.id === milestoneId()) : undefined);
  const chips = createMemo((): Chip[] => {
    const m = pickedMilestone();
    return [
      ...(priority() ? [{ key: 'priority', label: `Priority: ${priority()}` }] : []),
      ...tags().map((t) => ({ key: `tag:${t}`, label: t })),
      ...(m ? [{ key: 'milestone', label: milestoneLabel(m) }] : []),
    ];
  });
  function removeChip(key: string) {
    if (key === 'priority') setPriority('');
    else if (key === 'milestone') setMilestoneId('');
    else setTags((prev) => prev.filter((t) => `tag:${t}` !== key));
  }
  function clearFilters() {
    setPriority('');
    setTags([]);
    setMilestoneId('');
  }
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
    setMilestoneId('');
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
      searchPlaceholder="Search work items..."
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
        </>
      }
      filters={
        <FilterPopover active={chips().length} onClear={clearFilters}>
          <Show when={scoped()}>
            <void-field label="Milestone">
              <void-select size="sm">
                <select
                  data-filter="milestone"
                  value={scope() === 'all' ? 'all' : pickedMilestone()?.id ?? ''}
                  onChange={(e: Event) => {
                    const v = (e.target as HTMLSelectElement).value;
                    chooseScope(v === 'all' ? 'all' : 'active');
                    setMilestoneId(v === 'all' ? '' : v);
                  }}
                >
                  <option value="" selected={scope() === 'active' && !pickedMilestone()}>Active milestones</option>
                  <For each={activeMilestones().length > 1 ? activeMilestones() : []}>
                    {(m) => <option value={m.id} selected={pickedMilestone()?.id === m.id}>{milestoneLabel(m)}</option>}
                  </For>
                  <option value="all" selected={scope() === 'all'}>All</option>
                </select>
              </void-select>
            </void-field>
          </Show>
          <void-field label="Priority">
            <void-select size="sm">
              <select data-filter="priority" value={priority()} onChange={(e: Event) => setPriority((e.target as HTMLSelectElement).value)}>
                <option value="" selected={!priority()}>All priorities</option>
                <For each={PRIORITIES}>{(p) => <option value={p} selected={p === priority()}>{p}</option>}</For>
              </select>
            </void-select>
          </void-field>
          <Show when={tagOptions().length > 0}>
            <void-field label="Tags">
              <void-select size="sm">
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
            </void-field>
          </Show>
        </FilterPopover>
      }
      chips={<FilterChips chips={chips()} onRemove={removeChip} onClear={clearFilters} />}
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
          planning={{ milestones: milestones() ?? [], scope: scope(), milestoneId: pickedMilestone()?.id, place }}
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
