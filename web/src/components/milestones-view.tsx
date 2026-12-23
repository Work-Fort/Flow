// SPDX-License-Identifier: Apache-2.0
// Top-level Milestones tab: org/team/project milestones in rank order with
// cross-instance progress, active-rank reordering, activate/complete and the
// ranked cross-project item list of each milestone.
import { createMemo, createSignal, For, Show } from 'solid-js';
import { DataTable, type DataTableColumn } from './primitives/data-table';
import { ItemLink } from './primitives/item-link';
import { StackedSections, type StackedSection } from './primitives/stacked-sections';
import { MilestoneCompleteDialog, MilestoneEditDialog } from './milestone-dialogs';
import { errorText } from '../lib/errors';
import { TagList } from './tag-list';
import { priorityColor } from '../lib/item-columns';
import { compareRank, isTerminalStep } from '../lib/planning';
import { createResource } from '../lib/resource';
import { fetchInstance, fetchInstances, type Instance } from '../stores/instances';
import {
  milestonesAPI,
  moveId,
  ORG_SCOPE_ID,
  sortMilestones,
  type Milestone,
  type MilestoneScopeType,
} from '../stores/milestones';
import { createProjectsStore } from '../stores/projects';
import { fetchTemplate, stepName, type Template } from '../stores/templates';
import { workItemPath, type WorkItem } from '../stores/work-items';

export interface MilestoneScope {
  scope_type: MilestoneScopeType;
  scope_id: string;
}

interface Props {
  /** Initial scope; defaults to the org. */
  scope?: MilestoneScope | null;
  /** Milestone to focus (deep link); its scope wins over `scope`. */
  milestoneId?: string | null;
  onOpenItem: (item: WorkItem) => void;
  /** Called when the user picks another scope in the scope switcher. */
  onScopeChange?: (scope: MilestoneScope) => void;
  /** Link target of an item (open in a new tab); defaults to its canonical path. */
  itemHref?: (item: WorkItem) => string;
}

interface ItemContext {
  instances: Map<string, Instance>;
  templates: Map<string, Template>;
}

const scopeKey = (s: MilestoneScope) => `${s.scope_type}:${s.scope_id}`;
function parseScopeKey(k: string): MilestoneScope {
  const i = k.indexOf(':');
  return { scope_type: k.slice(0, i) as MilestoneScopeType, scope_id: k.slice(i + 1) };
}

function formatDate(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
}

export function MilestonesView(props: Props) {
  const { projects } = createProjectsStore();
  const [allInstances] = createResource(() => fetchInstances().catch(() => [] as Instance[]));
  const teams = createMemo(() => [...new Set((allInstances() ?? []).map((i) => i.team_id).filter(Boolean))].sort());

  const [scope, setScope] = createSignal<MilestoneScope>(
    () => props.scope ?? { scope_type: 'org', scope_id: ORG_SCOPE_ID }
  );
  const [focus, setFocus] = createSignal<string | null>(() => props.milestoneId ?? null);

  // A deep-linked milestone selects its own scope.
  createResource(
    () => props.milestoneId ?? undefined,
    async (id) => {
      const m = await milestonesAPI.get(id);
      setScope({ scope_type: m.scope_type, scope_id: m.scope_id });
      setFocus(m.id);
      return m;
    }
  );

  const [list, { refetch }] = createResource(
    () => scope(),
    async (s) => sortMilestones((await milestonesAPI.list({ scope_type: s.scope_type, scope_id: s.scope_id })) ?? [])
  );
  const milestones = () => list() ?? [];
  const active = createMemo(() => milestones().filter((m) => m.status === 'active'));
  const planned = createMemo(() => milestones().filter((m) => m.status === 'planned'));
  const completed = createMemo(() => milestones().filter((m) => m.status === 'completed'));

  // Items of every milestone in scope, plus the instances/templates needed
  // to name steps and tell finished items from open ones.
  const [itemData, { refetch: refetchItems }] = createResource(
    () => list(),
    async (ms) => {
      const entries = await Promise.all(
        ms.map(async (m) => [m.id, ((await milestonesAPI.items(m.id).catch(() => [])) ?? []).sort(compareRank)] as const)
      );
      const items = new Map<string, WorkItem[]>(entries);
      const instIds = [...new Set([...items.values()].flat().map((i) => i.instance_id))];
      const instances = new Map<string, Instance>();
      await Promise.all(
        instIds.map(async (id) => {
          const known = allInstances()?.find((i) => i.id === id);
          const inst = known ?? (await fetchInstance(id).catch(() => undefined));
          if (inst) instances.set(id, inst);
        })
      );
      const templates = new Map<string, Template>();
      await Promise.all(
        [...new Set([...instances.values()].map((i) => i.template_id))].map(async (id) => {
          const t = await fetchTemplate(id).catch(() => undefined);
          if (t) templates.set(id, t);
        })
      );
      return { items, ctx: { instances, templates } as ItemContext };
    }
  );

  const itemsOf = (id: string) => itemData()?.items.get(id) ?? [];
  const templateOf = (item: WorkItem) => {
    const ctx = itemData()?.ctx;
    const inst = ctx?.instances.get(item.instance_id);
    return inst ? ctx?.templates.get(inst.template_id) : undefined;
  };
  const isDone = (item: WorkItem) => {
    const t = templateOf(item);
    return !!t && isTerminalStep(t, item.current_step_id);
  };
  const progress = (id: string) => {
    const items = itemsOf(id);
    const done = items.filter(isDone).length;
    return { done, total: items.length };
  };

  const [error, setError] = createSignal('');
  const [busy, setBusy] = createSignal(false);
  async function run(fn: () => Promise<unknown>) {
    setBusy(true);
    setError('');
    try {
      await fn();
      await refetch();
      void refetchItems();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  function reorder(group: Milestone[], m: Milestone, delta: number) {
    const ids = moveId(group.map((x) => x.id), m.id, delta);
    if (!ids) return;
    const s = scope();
    void run(() => milestonesAPI.reorder({ scope_type: s.scope_type, scope_id: s.scope_id, status: m.status as 'active' | 'planned', milestone_ids: ids }));
  }

  const [activateAt, setActivateAt] = createSignal<Record<string, number>>({});

  // Dialog state.
  const [editOpen, setEditOpen] = createSignal(false);
  const [editing, setEditing] = createSignal<Milestone | null>(null);
  const [completing, setCompleting] = createSignal<Milestone | null>(null);

  const scopeName = (s: MilestoneScope) => {
    if (s.scope_type === 'org') return 'Organization';
    if (s.scope_type === 'project') return `Project ${projects()?.find((p) => p.id === s.scope_id)?.name ?? s.scope_id}`;
    return `Team ${s.scope_id}`;
  };

  const instanceName = (id: string) => itemData()?.ctx.instances.get(id)?.name ?? id;
  const projectName = (id: string) => {
    const pid = itemData()?.ctx.instances.get(id)?.project_id;
    return pid ? projects()?.find((p) => p.id === pid)?.name ?? pid : '—';
  };

  const itemColumns: DataTableColumn<WorkItem>[] = [
    {
      key: 'rank',
      label: '#',
      render: (i) => <span data-void-type="caption">{itemsOfFor(i).findIndex((x) => x.id === i.id) + 1}</span>,
    },
    {
      key: 'title',
      label: 'Title',
      stack: 'title',
      render: (i) => (
        <ItemLink href={props.itemHref?.(i) ?? workItemPath(i.id)} label={`Open ${i.title || i.id}`} onOpen={() => props.onOpenItem(i)}>
          {i.title || i.id}
        </ItemLink>
      ),
    },
    { key: 'project', label: 'Project', render: (i) => <span>{projectName(i.instance_id)}</span> },
    { key: 'instance', label: 'Workflow', render: (i) => <span data-void-type="caption">{instanceName(i.instance_id)}</span> },
    {
      key: 'step',
      label: 'Step',
      render: (i) => (
        <void-badge size="sm" variant="outline" color={isDone(i) ? 'success' : 'default'}>
          {stepName(templateOf(i), i.current_step_id)}
        </void-badge>
      ),
    },
    { key: 'tags', label: 'Tags', render: (i) => <void-actions><TagList tags={i.tags} /></void-actions> },
    { key: 'priority', label: 'Priority', render: (i) => <void-badge size="sm" variant="outline" color={priorityColor(i.priority)}>{i.priority}</void-badge> },
  ];
  const itemsOfFor = (i: WorkItem) => (i.milestone_id ? itemsOf(i.milestone_id) : []);

  function progressBar(m: Milestone) {
    const p = () => progress(m.id);
    const pct = () => (p().total === 0 ? 0 : Math.round((p().done / p().total) * 100));
    return (
      <void-stack gap="tight" data-progress={m.id}>
        <void-progress size="sm" color={pct() === 100 ? 'success' : 'default'} value={pct()} max={100} aria-label={`${m.name} progress`}></void-progress>
        <span data-void-type="caption">{p().done}/{p().total} done</span>
      </void-stack>
    );
  }

  function meta(m: Milestone) {
    return (
      <>
        <span>{m.key}</span>
        <Show when={m.target_date}>
          <span> · target {formatDate(m.target_date)}</span>
        </Show>
      </>
    );
  }

  function body(m: Milestone) {
    return () => (
      <>
        <Show when={m.description}>
          <p>{m.description}</p>
        </Show>
        <DataTable label={`${m.name} items`} columns={itemColumns} rows={itemsOf(m.id)} rowKey={(i) => i.id} emptyText="No items planned in this milestone" />
      </>
    );
  }

  function activeActions(m: Milestone) {
    const idx = () => active().findIndex((x) => x.id === m.id);
    return (
      <>
        <void-button size="sm" variant="ghost" data-action="ms-up" aria-label={`Rank ${m.name} higher`} title="Rank higher" disabled={busy() || idx() <= 0} onClick={() => reorder(active(), m, -1)}>↑</void-button>
        <void-button size="sm" variant="ghost" data-action="ms-down" aria-label={`Rank ${m.name} lower`} title="Rank lower" disabled={busy() || idx() >= active().length - 1} onClick={() => reorder(active(), m, 1)}>↓</void-button>
        <void-button size="sm" variant="ghost" data-action="edit" disabled={busy()} onClick={() => { setEditing(m); setEditOpen(true); }}>Edit</void-button>
        <void-button size="sm" variant="outline" color="success" data-action="complete" disabled={busy()} onClick={() => setCompleting(m)}>Complete</void-button>
      </>
    );
  }

  function plannedActions(m: Milestone) {
    const idx = () => planned().findIndex((x) => x.id === m.id);
    const at = () => activateAt()[m.id] ?? active().length + 1;
    return (
      <>
        <void-button size="sm" variant="ghost" data-action="ms-up" aria-label={`Move ${m.name} up`} title="Move up" disabled={busy() || idx() <= 0} onClick={() => reorder(planned(), m, -1)}>↑</void-button>
        <void-button size="sm" variant="ghost" data-action="ms-down" aria-label={`Move ${m.name} down`} title="Move down" disabled={busy() || idx() >= planned().length - 1} onClick={() => reorder(planned(), m, 1)}>↓</void-button>
        <void-button size="sm" variant="ghost" data-action="edit" disabled={busy()} onClick={() => { setEditing(m); setEditOpen(true); }}>Edit</void-button>
        <void-select size="sm" aria-label={`Activation rank for ${m.name}`}>
          <select
            data-action="activate-position"
            onChange={(e: Event) => setActivateAt((o) => ({ ...o, [m.id]: Number((e.target as HTMLSelectElement).value) }))}
          >
            <For each={Array.from({ length: active().length + 1 }, (_, i) => i + 1)}>
              {(n) => <option value={n} selected={n === at()}>as #{n}</option>}
            </For>
          </select>
        </void-select>
        <void-button size="sm" variant="outline" color="info" data-action="activate" disabled={busy()} onClick={() => void run(() => milestonesAPI.activate(m.id, at()))}>
          Activate
        </void-button>
        <void-button size="sm" variant="ghost" data-action="complete" disabled={busy()} onClick={() => setCompleting(m)}>Complete</void-button>
      </>
    );
  }

  const sections = createMemo((): StackedSection[] => {
    const out: StackedSection[] = [];
    for (const m of active()) {
      out.push({
        id: m.id,
        title: m.name,
        badge: `#${m.position}`,
        tone: 'accent',
        meta: meta(m),
        detail: progressBar(m),
        actions: activeActions(m),
        count: itemsOf(m.id).length,
        collapsible: true,
        collapsed: !!focus() && focus() !== m.id,
        body: body(m),
      });
    }
    out.push({
      id: 'cutline',
      kind: 'divider',
      title: 'Active cutline',
      meta: active().length === 0 ? 'No active milestones in this scope' : `${active().length} active milestone${active().length === 1 ? '' : 's'} above the line`,
    });
    for (const m of planned()) {
      out.push({
        id: m.id,
        title: m.name,
        badge: 'planned',
        meta: meta(m),
        detail: progressBar(m),
        actions: plannedActions(m),
        count: itemsOf(m.id).length,
        collapsible: true,
        collapsed: focus() !== m.id,
        body: body(m),
      });
    }
    if (completed().length > 0) {
      out.push({
        id: 'completed',
        title: 'Completed',
        tone: 'muted',
        count: completed().length,
        collapsible: true,
        collapsed: !completed().some((m) => m.id === focus()),
        body: () => (
          <void-rows>
            <For each={completed()}>
              {(m) => (
                <void-row data-milestone={m.id}>
                  <void-row-text>
                    <span>{m.name}</span>
                    <span data-void-type="caption">{m.key}{m.completed_at ? ` · completed ${formatDate(m.completed_at)}` : ''}</span>
                  </void-row-text>
                  {progressBar(m)}
                </void-row>
              )}
            </For>
          </void-rows>
        ),
      });
    }
    return out;
  });

  const scopeOthers = () => milestones().filter((m) => m.status !== 'completed' && m.id !== completing()?.id);

  return (
    <>
      <void-page-head>
        <h1>Milestones</h1>
        <p>{scopeName(scope())}</p>
        <void-actions>
          <void-button variant="filled" data-action="new-milestone" onClick={() => { setEditing(null); setEditOpen(true); }}>
            New Milestone
          </void-button>
        </void-actions>
      </void-page-head>
      <void-toolbar label="Milestone scope">
        <void-select size="sm" aria-label="Scope">
        <select
          value={scopeKey(scope())}
          onChange={(e: Event) => {
            const next = parseScopeKey((e.target as HTMLSelectElement).value);
            setFocus(null);
            setScope(next);
            props.onScopeChange?.(next);
          }}
        >
          <option value={`org:${ORG_SCOPE_ID}`} selected={scope().scope_type === 'org'}>Organization</option>
          <optgroup label="Projects">
            <For each={projects() ?? []}>
              {(p) => <option value={`project:${p.id}`} selected={scopeKey(scope()) === `project:${p.id}`}>{p.name}</option>}
            </For>
          </optgroup>
          <Show when={teams().length > 0}>
            <optgroup label="Teams">
              <For each={teams()}>
                {(t) => <option value={`team:${t}`} selected={scopeKey(scope()) === `team:${t}`}>{t}</option>}
              </For>
            </optgroup>
          </Show>
        </select>
        </void-select>
      </void-toolbar>

      <Show when={error()}>
        <void-banner color="error" data-testid="milestone-error">
          <void-banner-description>{error()}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={list.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load milestones</void-banner-description>
        </void-banner>
      </Show>
      <Show when={list.loading && !list()}>
        <void-stack gap="tight">
          <void-skeleton shape="text" />
          <void-skeleton shape="text" />
        </void-stack>
      </Show>
      <Show when={list() && milestones().length === 0}>
        <void-empty bordered size="sm">
          <h3>No milestones</h3>
          <p>Create a milestone to plan work for {scopeName(scope()).toLowerCase()}.</p>
        </void-empty>
      </Show>
      <Show when={milestones().length > 0}>
        <StackedSections label="Milestones" sections={sections()} />
      </Show>

      <MilestoneEditDialog
        open={editOpen()}
        milestone={editing()}
        scopeLabel={scopeName(scope())}
        onCreate={async (b) => {
          const s = scope();
          await milestonesAPI.create({ ...b, scope_type: s.scope_type, scope_id: s.scope_id });
          await refetch();
        }}
        onPatch={async (id, b) => {
          await milestonesAPI.patch(id, b);
          await refetch();
        }}
        onDelete={async (id) => {
          await milestonesAPI.delete(id);
          await refetch();
        }}
        onClose={() => { setEditOpen(false); setEditing(null); }}
      />
      <MilestoneCompleteDialog
        open={!!completing()}
        milestone={completing()}
        others={scopeOthers()}
        openItems={completing() ? itemsOf(completing()!.id).filter((i) => !isDone(i)).length : undefined}
        onComplete={async (id, b) => {
          await milestonesAPI.complete(id, b);
          await refetch();
          void refetchItems();
        }}
        onClose={() => setCompleting(null)}
      />
    </>
  );
}
