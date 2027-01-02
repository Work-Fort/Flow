// SPDX-License-Identifier: Apache-2.0
// Backlog / list view: the full ordered stack — ranked active milestones,
// the active cutline, planned milestones, unassigned backlog and the
// (collapsed) icebox — with inline rank, move, promote and icebox controls.
import { createMemo, createSignal, For, Show } from 'solid-js';
import { BlockedNote } from '../blocked-note';
import { PriorityLabel } from '../priority-label';
import { StepState } from '../step-state';
import { DataTable, type DataTableColumn } from '../primitives/data-table';
import { ItemLink } from '../primitives/item-link';
import { OverflowMenu, type OverflowAction } from '../primitives/overflow-menu';
import { StackedSections, type StackedSection } from '../primitives/stacked-sections';
import { errorText } from '../../lib/errors';
import { formatZoned } from '../../lib/host-time-zone';
import { TagList } from '../tag-list';
import { DEFAULT_TABLE_COLUMNS, columnLabel, itemText } from '../../lib/item-columns';
import { isBlockedStep } from '../../lib/blocked-step';
import { buildStack, isBelowCutlineStarted, moveToMilestone, rankMove, type StackSection } from '../../lib/planning';
import type { WorkspaceViewProps } from '../../lib/view-registry';
import { milestoneLabel, type Milestone } from '../../stores/milestones';
import { workItemPath, type PlacementBody, type WorkItem } from '../../stores/work-items';

function formatDate(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : formatZoned(d, undefined, { year: 'numeric', month: 'short', day: 'numeric' });
}

/** Ordered backlog stack honoring `table_columns`. */
export function ListView(props: WorkspaceViewProps) {
  const stepById = () => new Map(props.steps.map((s) => [s.id, s]));
  const stepName = (id: string) => stepById().get(id)?.name || id;
  const milestones = () => props.planning?.milestones ?? [];
  const milestoneById = createMemo(() => new Map(milestones().map((m) => [m.id, m])));
  const openMilestones = () => milestones().filter((m) => m.status !== 'completed');
  const topActive = () => milestones().find((m) => m.status === 'active');

  const [pending, setPending] = createSignal<string | null>(null);
  const [error, setError] = createSignal('');
  /** The item whose milestone is being picked. */
  const [picking, setPicking] = createSignal<string | null>(null);

  async function place(item: WorkItem, body: PlacementBody | null) {
    if (!body || !props.planning) return;
    setPending(item.id);
    setError('');
    try {
      await props.planning.place(item, body);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setPending(null);
    }
  }

  const columns = (group: WorkItem[]): DataTableColumn<WorkItem>[] => {
    const keys = props.config.table_columns ?? DEFAULT_TABLE_COLUMNS;
    const withTitle = keys.includes('title') ? keys : ['title', ...keys];
    const cols: DataTableColumn<WorkItem>[] = withTitle.map((key) => ({
      key,
      label: columnLabel(key),
      stack: key === 'title' ? ('title' as const) : undefined,
      render: (item: WorkItem) => {
        if (key === 'title') {
          return (
            <>
              <void-actions>
                <ItemLink href={props.itemHref?.(item) ?? workItemPath(item.id)} onOpen={() => props.openItem(item)}>
                  {item.title || item.id}
                </ItemLink>
                <Show when={!withTitle.includes('tags')}>
                  <TagList tags={item.tags} />
                </Show>
                <Show when={props.blocked?.has(item.id)}>
                  <void-badge size="sm" color="error" data-cue="blocked" title={props.blocked!.get(item.id)}>blocked</void-badge>
                </Show>
                <Show when={isBelowCutlineStarted(props.template, item, milestoneById())}>
                  <void-badge size="sm" variant="outline" color="warning" data-cue="below-cutline" title="Started, but below the active cutline">
                    below cutline
                  </void-badge>
                </Show>
              </void-actions>
              <Show when={isBlockedStep(item.current_step_id)}>
                <BlockedNote reason={props.blockReason?.(item.id)} />
              </Show>
            </>
          );
        }
        if (key === 'step') {
          return <StepState template={props.template} stepId={item.current_step_id} />;
        }
        if (key === 'tags') {
          return <void-actions><TagList tags={item.tags} /></void-actions>;
        }
        if (key === 'priority') {
          return <PriorityLabel priority={item.priority} />;
        }
        return <span>{itemText(item, key, stepName)}</span>;
      },
    }));
    if (props.planning) {
      cols.push({ key: 'plan', label: 'Plan', stack: 'actions', render: (item: WorkItem) => planControls(item, group) });
    }
    return cols;
  };

  function planControls(item: WorkItem, group: WorkItem[]) {
    const idx = () => group.findIndex((x) => x.id === item.id);
    const busy = () => pending() !== null;
    const iced = item.bucket === 'icebox';
    const top = topActive();
    const canPromote = !iced && !!top && item.milestone_id !== top.id;
    // Select value of the item's current placement.
    const placement = () => {
      if (iced) return '__icebox';
      const m = item.milestone_id ? milestoneById().get(item.milestone_id) : undefined;
      return m && m.status !== 'completed' ? m.id : '';
    };
    const firstInTop = () => firstOf(top!.id);
    const actions = (): OverflowAction[] => [
      { id: 'rank-up', label: 'Move up', disabled: busy() || idx() <= 0, onSelect: () => void place(item, rankMove(group, item, -1)) },
      { id: 'rank-down', label: 'Move down', disabled: busy() || idx() < 0 || idx() >= group.length - 1, onSelect: () => void place(item, rankMove(group, item, 1)) },
      { id: 'change-milestone', label: 'Change milestone', disabled: busy(), onSelect: () => setPicking(item.id) },
      ...(canPromote
        ? [{
            id: 'promote',
            label: 'Move to Active',
            title: `Move to ${milestoneLabel(top!)}`,
            disabled: busy(),
            onSelect: () => void place(item, { ...moveToMilestone(top!.id), ...(firstInTop() ? { before_item_id: firstInTop() } : {}) }),
          }]
        : []),
      ...(iced ? [] : [{ id: 'icebox', label: 'Move to Icebox', destructive: true, disabled: busy(), onSelect: () => void place(item, { bucket: 'icebox' }) }]),
    ];
    return (
      <void-actions data-plan={item.id} justify="end" style={{ 'flex-wrap': 'nowrap' }}>
        <Show when={picking() === item.id}>
          <void-select size="sm" aria-label={`Milestone for ${item.title || item.id}`}>
            <select
              data-action="move-milestone"
              disabled={busy()}
              ref={(el: HTMLSelectElement) => setTimeout(() => el.focus())}
              onKeyDown={(e: KeyboardEvent) => {
                if (e.key === 'Escape') setPicking(null);
              }}
              onBlur={() => setPicking(null)}
              onChange={(e: Event) => {
                const v = (e.currentTarget as HTMLSelectElement).value;
                setPicking(null);
                if (v !== placement()) void place(item, moveToMilestone(v));
              }}
            >
              <Show when={iced}>
                <option value="__icebox" selected disabled>Icebox</option>
              </Show>
              <For each={openMilestones()}>
                {(m) => (
                  <option value={m.id} selected={placement() === m.id}>
                    {milestoneLabel(m)}
                  </option>
                )}
              </For>
              <option value="" selected={placement() === ''}>
                Unassigned
              </option>
            </select>
          </void-select>
        </Show>
        <Show when={iced && picking() !== item.id}>
          <void-button size="sm" variant="outline" data-action="unicebox" disabled={busy()} onClick={() => void place(item, { bucket: 'backlog' })}>
            Un-icebox
          </void-button>
        </Show>
        <OverflowMenu size="sm" actions={actions()} />
      </void-actions>
    );
  }

  const stack = createMemo(() => buildStack(props.items, milestones()));
  const firstOf = (milestoneId: string) => stack().find((s) => s.id === milestoneId)?.items[0]?.id;

  const table = (s: StackSection, empty: string) => () => (
    <DataTable
      label={`${props.template.name} items: ${sectionName(s)}`}
      columns={columns(s.items)}
      rows={s.items}
      rowKey={(i) => i.id}
      emptyText={empty}
    />
  );

  function sectionName(s: StackSection): string {
    switch (s.kind) {
      case 'milestone':
        return s.milestone!.name;
      case 'unassigned':
        return 'Unassigned';
      case 'completed':
        return 'Completed milestones';
      case 'icebox':
        return 'Icebox';
      default:
        return 'Active cutline';
    }
  }

  function milestoneMeta(m: Milestone) {
    const parts: string[] = [m.scope_type];
    if (m.target_date) parts.push(`target ${formatDate(m.target_date)}`);
    return parts.join(' · ');
  }

  const sections = createMemo((): StackedSection[] =>
    stack().map((s): StackedSection => {
      switch (s.kind) {
        case 'milestone': {
          const m = s.milestone!;
          const active = m.status === 'active';
          return {
            id: s.id,
            title: m.name,
            badge: active ? `#${m.position}` : 'planned',
            tone: active ? 'accent' : 'default',
            meta: milestoneMeta(m),
            count: s.items.length,
            collapsible: true,
            body: table(s, active ? 'No items in this milestone' : 'Nothing planned yet'),
          };
        }
        case 'cutline': {
          const n = milestones().filter((m) => m.status === 'active').length;
          return {
            id: s.id,
            kind: 'divider',
            title: 'Active cutline',
            meta: n === 0 ? 'No active milestones. Everything below is not yet committed.' : 'Work above this line is committed',
          };
        }
        case 'unassigned':
          return { id: s.id, title: 'Unassigned', tone: 'muted', count: s.items.length, collapsible: true, body: table(s, 'No unassigned items') };
        case 'completed':
          return { id: s.id, title: 'Completed milestones', tone: 'muted', count: s.items.length, collapsible: true, collapsed: true, body: table(s, 'No items') };
        default:
          return {
            id: s.id,
            title: 'Icebox',
            badge: 'parked',
            tone: 'muted',
            count: s.items.length,
            collapsible: true,
            collapsed: true,
            body: table(s, 'The icebox is empty'),
          };
      }
    })
  );

  return (
    <void-stack gap="inside">
      <Show when={error()}>
        <void-banner color="error" data-testid="plan-error">
          <void-banner-description>{error()}</void-banner-description>
        </void-banner>
      </Show>
      <StackedSections label={`${props.template.name} backlog`} sections={sections()} />
    </void-stack>
  );
}
