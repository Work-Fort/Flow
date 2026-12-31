// SPDX-License-Identifier: Apache-2.0
// The items of one milestone, those of linked milestones included: a Kanban
// board or a list, flat by priority or in collapsible groups by workflow or
// project.
import { createMemo, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { DataTable, type DataTableColumn } from './primitives/data-table';
import { ItemLink } from './primitives/item-link';
import { LaneBoard } from './primitives/lane-board';
import { StackedSections, type StackedSection } from './primitives/stacked-sections';
import { TagList } from './tag-list';
import { priorityColor } from '../lib/item-columns';
import {
  buildBoard,
  groupItems,
  originLabel,
  spansProjects,
  type ItemOrigin,
  type MilestoneGrouping,
  type MilestoneItemsView,
} from '../lib/milestone-board';
import type { Milestone } from '../stores/milestones';
import { stepName, type Template } from '../stores/templates';
import type { WorkItem } from '../stores/work-items';

export interface MilestoneItemsProps {
  milestone: Milestone;
  /** In display order. */
  items: WorkItem[];
  view: MilestoneItemsView;
  grouping: MilestoneGrouping;
  templateOf: (item: WorkItem) => Template | undefined;
  originOf: (item: WorkItem) => ItemOrigin;
  isDone: (item: WorkItem) => boolean;
  /** Name of the linked milestone an item rolled up from. */
  milestoneName: (id: string) => string;
  itemHref: (item: WorkItem) => string;
  onOpenItem: (item: WorkItem) => void;
}

/** Progress bar with its done/total count. */
export function DoneProgress(props: { id: string; label: string; done: number; total: number }) {
  const pct = () => (props.total === 0 ? 0 : Math.round((props.done / props.total) * 100));
  return (
    <void-stack gap="tight" data-progress={props.id}>
      <void-progress size="sm" color={pct() === 100 ? 'success' : 'default'} value={pct()} max={100} aria-label={`${props.label} progress`}></void-progress>
      <span data-void-type="caption">{props.done}/{props.total} done</span>
    </void-stack>
  );
}

export function MilestoneItems(props: MilestoneItemsProps) {
  // Decided for the whole milestone, so an item's pill reads the same in every grouping.
  const multiProject = createMemo(() => spansProjects(props.items, props.originOf));

  const groups = createMemo((): StackedSection[] => {
    const by = props.grouping;
    if (by === 'priority') return [];
    return groupItems(props.items, by, props.originOf).map((g) => {
      const done = g.items.filter(props.isDone).length;
      const id = `${props.milestone.id}-${by}-${g.id || 'none'}`;
      return {
        id,
        title: g.title,
        meta: g.project && multiProject() ? g.project : undefined,
        count: g.items.length,
        detail: <DoneProgress id={id} label={g.title} done={done} total={g.items.length} />,
        collapsible: true,
        body: () => layout(g.items, `${props.milestone.name}: ${g.title}`),
      };
    });
  });

  return (
    <Show when={props.items.length > 0} fallback={<p data-void-type="caption">No items planned in this milestone</p>}>
      <Show when={props.grouping !== 'priority'} fallback={<>{layout(props.items, props.milestone.name)}</>}>
        <StackedSections label={`${props.milestone.name} by ${props.grouping}`} level={4} sections={groups()} />
      </Show>
    </Show>
  );

  function layout(items: WorkItem[], label: string): JSX.Element {
    return (
      <Show
        when={props.view === 'kanban'}
        fallback={<DataTable label={`${label} items`} columns={columns(items)} rows={items} rowKey={(i) => i.id} />}
      >
        {board(items, label)}
      </Show>
    );
  }

  function board(items: WorkItem[], label: string) {
    const b = buildBoard(items, props.templateOf);
    return (
      <LaneBoard
        label={`${label} board`}
        level={4}
        emptyText="No items"
        lanes={b.lanes.map((l) => ({ id: l.id, label: l.name || l.key, badge: l.type === 'gate' ? 'gate' : undefined }))}
        itemsOf={(id) => b.items.get(id) ?? []}
        card={(i) => card(i, b.lifecycle)}
      />
    );
  }

  function card(item: WorkItem, showStep: boolean) {
    return (
      <void-card padding="sm" data-item={item.id} style={{ '--void-card-header-rule': 'none' }}>
        <void-card-header>
          <void-card-title>{link(item)}</void-card-title>
        </void-card-header>
        <void-card-body>
          <void-actions>
            {priorityBadge(item)}
            {showStep ? stepBadge(item) : null}
            {originPill(item)}
            {linkedTag(item)}
          </void-actions>
        </void-card-body>
      </void-card>
    );
  }

  function columns(items: WorkItem[]): DataTableColumn<WorkItem>[] {
    const position = new Map(items.map((i, n) => [i.id, n + 1]));
    return [
      { key: 'rank', label: '#', render: (i) => <span data-void-type="caption">{position.get(i.id)}</span> },
      { key: 'title', label: 'Title', stack: 'title', render: link },
      { key: 'step', label: 'Step', render: stepBadge },
      { key: 'tags', label: 'Tags', render: (i) => <void-actions><TagList tags={i.tags} /></void-actions> },
      { key: 'priority', label: 'Priority', render: priorityBadge },
      { key: 'origin', label: 'Origin', render: (i) => <>{originPill(i)} {linkedTag(i)}</> },
    ];
  }

  function link(item: WorkItem) {
    return (
      <ItemLink href={props.itemHref(item)} label={`Open ${item.title || item.id}`} onOpen={() => props.onOpenItem(item)}>
        {item.title || item.id}
      </ItemLink>
    );
  }

  function priorityBadge(item: WorkItem) {
    return <void-badge size="sm" variant="outline" color={priorityColor(item.priority)} data-priority>{item.priority}</void-badge>;
  }

  function stepBadge(item: WorkItem) {
    return (
      <void-badge size="sm" variant="outline" color={props.isDone(item) ? 'success' : 'default'} data-step={item.current_step_id}>
        {stepName(props.templateOf(item), item.current_step_id)}
      </void-badge>
    );
  }

  function originPill(item: WorkItem) {
    return <void-badge size="sm" variant="outline" data-origin>{originLabel(props.originOf(item), multiProject())}</void-badge>;
  }

  /** Names the linked milestone an item rolled up from. */
  function linkedTag(item: WorkItem) {
    const id = item.milestone_id;
    if (!id || id === props.milestone.id) return null;
    return (
      <void-badge size="sm" variant="outline" color="info" data-linked-milestone={id} title="From a linked milestone">
        {props.milestoneName(id)}
      </void-badge>
    );
  }
}
