// SPDX-License-Identifier: Apache-2.0
import { createMemo, For, Show } from 'solid-js';
import { BlockedNote } from '../blocked-note';
import { PriorityLabel } from '../priority-label';
import { TagList } from '../tag-list';
import { CARD_HEADER, LaneBoard, type BoardLane } from '../primitives/lane-board';
import { DEFAULT_CARD_FIELDS, columnLabel, itemText } from '../../lib/item-columns';
import { isBlockedStep } from '../../lib/blocked-step';
import { compareRank, isBelowCutlineStarted, itemHorizon } from '../../lib/planning';
import type { WorkspaceViewProps } from '../../lib/view-registry';
import { milestoneLabel } from '../../stores/milestones';
import type { Step } from '../../stores/templates';
import type { WorkItem } from '../../stores/work-items';

/**
 * Step lanes: one per template step, ordered by position, side by side. With
 * active milestones and the workspace in "active" scope, only their items
 * are shown, ordered by milestone rank; the workspace may pick one of them.
 */
export function KanbanView(props: WorkspaceViewProps) {
  const collapsible = (s: Step) => (props.config.collapsed_steps ?? []).some((c) => c === s.id || c === s.key);
  const lanes = createMemo((): BoardLane[] =>
    props.steps.map((s) => ({ id: s.id, label: s.name || s.key, badge: s.type === 'gate' ? 'gate' : undefined, collapsible: collapsible(s) }))
  );

  // Keys that tell a reader nothing stay off the card unless asked for.
  const cardFields = (item: WorkItem) =>
    (props.config.card_fields ?? DEFAULT_CARD_FIELDS.filter((k) => k !== 'priority' || item.priority !== 'normal')).filter(
      (k) => k !== 'tags' && itemText(item, k) !== ''
    );
  const cardText = (item: WorkItem, key: string) =>
    (key === 'assigned_agent_id' || key === 'assignee') && item.assigned_agent_id && props.ownerName
      ? props.ownerName(item.assigned_agent_id)
      : itemText(item, key);

  const milestones = () => props.planning?.milestones ?? [];
  const milestoneById = createMemo(() => new Map(milestones().map((m) => [m.id, m])));
  const active = createMemo(() => milestones().filter((m) => m.status === 'active'));
  const activeOnly = () => props.planning?.scope === 'active' && active().length > 0;

  const picked = () => {
    const id = props.planning?.milestoneId;
    return id && active().some((m) => m.id === id) ? id : undefined;
  };

  // Milestone rank order: index of the item's milestone in the stack, then item rank.
  const order = createMemo(() => new Map(milestones().map((m, i) => [m.id, i])));
  const visible = createMemo(() => {
    let list = props.items;
    if (activeOnly()) {
      list = list.filter((i) => itemHorizon(i, milestoneById()) === 'active');
      if (picked()) list = list.filter((i) => i.milestone_id === picked());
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

  return (
    <LaneBoard label={props.name} lanes={lanes()} itemsOf={(id) => byStep().get(id) ?? []} card={card} emptyText="No items" fill />
  );

  function card(item: WorkItem) {
    const m = () => (item.milestone_id ? milestoneById().get(item.milestone_id) : undefined);
    const below = () => isBelowCutlineStarted(props.template, item, milestoneById());
    const blocked = () => !!props.blocked?.has(item.id);
    const showMilestone = () => !!m() && !(activeOnly() && picked());
    const waits = () => isBlockedStep(item.current_step_id);
    const bare = () => !waits() && !blocked() && !below() && item.bucket !== 'icebox' && !showMilestone() && !item.tags?.length && cardFields(item).length === 0;
    return (
      <void-card padding="sm" data-item={item.id} style={{ '--void-card-header-rule': 'none' }}>
        <void-card-header style={CARD_HEADER}>
          <void-card-title>
            <button type="button" onClick={() => props.openItem(item)}>
              {item.title || item.id}
            </button>
          </void-card-title>
        </void-card-header>
        <Show when={!bare()}>
          <void-card-body>
            <Show when={waits()}><BlockedNote reason={props.blockReason?.(item.id)} /></Show>
            <void-actions>
              <Show when={blocked()}>
                <void-badge size="sm" color="error" data-cue="blocked" title={props.blocked!.get(item.id)}>blocked</void-badge>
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
                <span data-void-type="caption" data-milestone={m()!.id}>{milestoneLabel(m()!)}</span>
              </Show>
              <For each={cardFields(item)}>
                {(key) => (
                  <Show
                    when={key === 'priority'}
                    fallback={<span data-void-type="caption" title={columnLabel(key)}>{cardText(item, key)}</span>}
                  >
                    <PriorityLabel priority={item.priority} />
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
