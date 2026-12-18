// SPDX-License-Identifier: Apache-2.0
import { createMemo, createSignal, For, Show } from 'solid-js';
import { FilterPills } from '../primitives/filter-pills';
import { SwimlaneBoard } from '../primitives/swimlane-board';
import { DEFAULT_CARD_FIELDS, columnLabel, itemText, priorityColor } from '../../lib/item-columns';
import { compareRank, isBelowCutlineStarted, itemHorizon } from '../../lib/planning';
import type { WorkspaceViewProps } from '../../lib/view-registry';
import { milestoneLabel } from '../../stores/milestones';
import type { WorkItem } from '../../stores/work-items';

const ALL_ACTIVE = '__all_active';

/**
 * Step swimlanes: one lane per template step, ordered by position. With
 * active milestones and the workspace in "active" scope, only their items
 * are shown, ordered by milestone rank; filter pills pick one milestone.
 */
export function KanbanView(props: WorkspaceViewProps) {
  const collapsed = () => new Set(props.config.collapsed_steps ?? []);
  const lanes = () =>
    props.steps.map((s) => ({
      id: s.id,
      label: s.name || s.key,
      badge: s.type,
      collapsed: collapsed().has(s.id) || collapsed().has(s.key),
    }));
  const cardFields = () => props.config.card_fields ?? DEFAULT_CARD_FIELDS;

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
      <SwimlaneBoard
        label={`${props.template.name} board`}
        lanes={lanes()}
        items={visible()}
        laneOf={(i: WorkItem) => i.current_step_id}
        emptyLaneText="No items"
        renderCard={(item: WorkItem) => {
          const m = () => (item.milestone_id ? milestoneById().get(item.milestone_id) : undefined);
          return (
            <void-card padding="sm" data-item={item.id}>
              <void-card-header>
                <void-card-title>
                  <button type="button" onClick={() => props.openItem(item)}>
                    {item.title || item.id}
                  </button>
                </void-card-title>
              </void-card-header>
              <void-card-body>
                <void-actions>
                  <Show when={isBelowCutlineStarted(props.template, item, milestoneById())}>
                    <void-badge size="sm" variant="outline" color="warning" data-cue="below-cutline" title="Started, but below the active cutline">
                      below cutline
                    </void-badge>
                  </Show>
                  <Show when={item.bucket === 'icebox'}>
                    <void-badge size="sm" variant="outline" color="info" data-cue="icebox">icebox</void-badge>
                  </Show>
                  <Show when={m() && !(activeOnly() && selectedPill() !== ALL_ACTIVE)}>
                    <void-badge size="sm" variant="outline" color={m()!.status === 'active' ? 'info' : 'default'} data-milestone={m()!.id}>
                      {milestoneLabel(m()!)}
                    </void-badge>
                  </Show>
                  <For each={cardFields()}>
                    {(key) => (
                      <Show when={key === 'priority'} fallback={
                        <Show when={itemText(item, key) !== '—'}>
                          <span data-void-type="caption" title={columnLabel(key)}>{itemText(item, key)}</span>
                        </Show>
                      }>
                        <void-badge size="sm" variant="outline" color={priorityColor(item.priority)}>{item.priority}</void-badge>
                      </Show>
                    )}
                  </For>
                </void-actions>
              </void-card-body>
            </void-card>
          );
        }}
      />
    </void-stack>
  );
}
