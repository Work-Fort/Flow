// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, Show } from 'solid-js';
import { FilterPills } from '../primitives/filter-pills';
import { TagList } from '../tag-list';
import { DEFAULT_CARD_FIELDS, columnLabel, itemText, priorityColor } from '../../lib/item-columns';
import { compareRank, isBelowCutlineStarted, itemHorizon } from '../../lib/planning';
import type { WorkspaceViewProps } from '../../lib/view-registry';
import { milestoneLabel } from '../../stores/milestones';
import type { Step } from '../../stores/templates';
import type { WorkItem } from '../../stores/work-items';

const ALL_ACTIVE = '__all_active';

/** A long lane scrolls its own cards once the board is this tall. */
const BOARD_HEIGHT = 'max(24rem, 75dvh)';

/**
 * Step lanes: one per template step, ordered by position, side by side. With
 * active milestones and the workspace in "active" scope, only their items
 * are shown, ordered by milestone rank; filter pills pick one milestone.
 */
export function KanbanView(props: WorkspaceViewProps) {
  const [expanded, setExpanded] = createSignal<Record<string, boolean>>({});
  const collapsible = (s: Step) => (props.config.collapsed_steps ?? []).some((c) => c === s.id || c === s.key);
  const isCollapsed = (s: Step) => collapsible(s) && !expanded()[s.id];

  // Keys that tell a reader nothing stay off the card unless asked for.
  const cardFields = (item: WorkItem) =>
    (props.config.card_fields ?? DEFAULT_CARD_FIELDS.filter((k) => k !== 'priority' || item.priority !== 'normal')).filter(
      (k) => k !== 'tags' && itemText(item, k) !== '—'
    );
  const cardText = (item: WorkItem, key: string) =>
    (key === 'assigned_agent_id' || key === 'assignee') && item.assigned_agent_id && props.ownerName
      ? props.ownerName(item.assigned_agent_id)
      : itemText(item, key);

  const milestones = () => props.planning?.milestones ?? [];
  const milestoneById = createMemo(() => new Map(milestones().map((m) => [m.id, m])));
  const active = createMemo(() => milestones().filter((m) => m.status === 'active'));
  const activeOnly = () => props.planning?.scope === 'active' && active().length > 0;

  const [pill, setPill] = createSignal(ALL_ACTIVE);
  const selectedPill = () => (pill() === ALL_ACTIVE || active().some((m) => m.id === pill()) ? pill() : ALL_ACTIVE);

  // Milestone rank order: index of the item's milestone in the stack, then item rank.
  const order = createMemo(() => new Map(milestones().map((m, i) => [m.id, i])));
  const visible = createMemo(() => {
    let list = props.items;
    if (activeOnly()) {
      list = list.filter((i) => itemHorizon(i, milestoneById()) === 'active');
      if (selectedPill() !== ALL_ACTIVE) list = list.filter((i) => i.milestone_id === selectedPill());
      const o = order();
      return [...list].sort(
        (a, b) => (o.get(a.milestone_id ?? '') ?? 1e9) - (o.get(b.milestone_id ?? '') ?? 1e9) || compareRank(a, b)
      );
    }
    return list;
  });

  const byStep = createMemo(() => {
    const map = new Map<string, WorkItem[]>();
    for (const s of props.steps) map.set(s.id, []);
    for (const i of visible()) map.get(i.current_step_id)?.push(i);
    return map;
  });

  const pills = createMemo(() => {
    const counts = new Map<string, number>();
    for (const i of props.items) if (i.milestone_id) counts.set(i.milestone_id, (counts.get(i.milestone_id) ?? 0) + 1);
    const total = active().reduce((n, m) => n + (counts.get(m.id) ?? 0), 0);
    return [
      { id: ALL_ACTIVE, label: 'All active', count: total },
      ...active().map((m) => ({ id: m.id, label: milestoneLabel(m), count: counts.get(m.id) ?? 0 })),
    ];
  });

  return (
    <void-stack gap="inside">
      <Show when={activeOnly() && active().length > 1}>
        <void-toolbar label="Milestone filter">
          <FilterPills label="Active milestone" options={pills()} value={selectedPill()} onChange={setPill} />
        </void-toolbar>
      </Show>
      <void-board
        role="group"
        aria-label={props.name}
        tabindex={visible().length === 0 ? 0 : undefined}
        style={{ '--void-board-height': BOARD_HEIGHT }}
      >
        <For each={props.steps}>{(step) => lane(step)}</For>
      </void-board>
    </void-stack>
  );

  function lane(step: Step) {
    const label = step.name || step.key;
    const items = () => byStep().get(step.id) ?? [];
    return (
      <void-board-column data-lane={step.id} style={{ 'flex-basis': items().length === 0 || isCollapsed(step) ? 'auto' : undefined }}>
        <void-board-column-head>
          <h2>{label}</h2>
          <span data-void-type="caption" data-lane-count="">{items().length}</span>
          <Show when={step.type === 'gate'}>
            <void-badge variant="outline" size="sm">gate</void-badge>
          </Show>
          <Show when={collapsible(step) && items().length > 0}>
            <void-actions>
              <void-button
                variant="ghost"
                size="sm"
                data-lane-toggle=""
                aria-expanded={isCollapsed(step) ? 'false' : 'true'}
                aria-label={isCollapsed(step) ? `Show the items of ${label}` : `Hide the items of ${label}`}
                onClick={() => setExpanded((e) => ({ ...e, [step.id]: isCollapsed(step) }))}
              >
                {isCollapsed(step) ? 'Show' : 'Hide'}
              </void-button>
            </void-actions>
          </Show>
        </void-board-column-head>
        <Show when={!isCollapsed(step)}>
          <For each={items()}>{(item) => card(item)}</For>
        </Show>
      </void-board-column>
    );
  }

  function card(item: WorkItem) {
    const m = () => (item.milestone_id ? milestoneById().get(item.milestone_id) : undefined);
    const below = () => isBelowCutlineStarted(props.template, item, milestoneById());
    const blocked = () => !!props.blocked?.has(item.id);
    const showMilestone = () => !!m() && !(activeOnly() && selectedPill() !== ALL_ACTIVE);
    const bare = () => !blocked() && !below() && item.bucket !== 'icebox' && !showMilestone() && !item.tags?.length && cardFields(item).length === 0;
    return (
      <void-card padding="sm" data-item={item.id}>
        <void-card-header>
          <void-card-title>
            <button type="button" onClick={() => props.openItem(item)}>
              {item.title || item.id}
            </button>
          </void-card-title>
        </void-card-header>
        <Show when={!bare()}>
          <void-card-body>
            <void-actions>
              <Show when={blocked()}>
                <void-badge size="sm" color="error" data-cue="blocked">blocked</void-badge>
              </Show>
              <Show when={below()}>
                <void-badge size="sm" variant="outline" color="warning" data-cue="below-cutline" title="Started, but below the active cutline">
                  below cutline
                </void-badge>
              </Show>
              <Show when={item.bucket === 'icebox'}>
                <void-badge size="sm" variant="outline" color="info" data-cue="icebox">icebox</void-badge>
              </Show>
              <Show when={showMilestone()}>
                <void-badge size="sm" variant="outline" color={m()!.status === 'active' ? 'info' : 'default'} data-milestone={m()!.id}>
                  {milestoneLabel(m()!)}
                </void-badge>
              </Show>
              <For each={cardFields(item)}>
                {(key) => (
                  <Show
                    when={key === 'priority'}
                    fallback={<span data-void-type="caption" title={columnLabel(key)}>{cardText(item, key)}</span>}
                  >
                    <void-badge size="sm" variant="outline" color={priorityColor(item.priority)}>{item.priority}</void-badge>
                  </Show>
                )}
              </For>
              <TagList tags={item.tags} />
            </void-actions>
          </void-card-body>
        </Show>
      </void-card>
    );
  }
}
