// SPDX-License-Identifier: Apache-2.0
// Generic swimlane (kanban) board. Domain-agnostic: it knows nothing about
// Flow, only lanes, items, and how to place/render an item — so it can be
// upstreamed to @voidable/ui unchanged.
import { createMemo, createSignal, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';

export interface SwimlaneLane {
  id: string;
  label: string;
  /** Short tag shown beside the label (e.g. "gate"). */
  badge?: string;
  /** Initial collapsed state. */
  collapsed?: boolean;
}

export interface SwimlaneBoardProps<T> {
  lanes: SwimlaneLane[];
  items: T[];
  laneOf: (item: T) => string;
  renderCard: (item: T) => JSX.Element;
  /** Accessible label for the board region. */
  label?: string;
  emptyLaneText?: string;
}

export function SwimlaneBoard<T>(props: SwimlaneBoardProps<T>) {
  const [overrides, setOverrides] = createSignal<Record<string, boolean>>({});

  const grouped = createMemo(() => {
    const map = new Map<string, T[]>();
    for (const lane of props.lanes) map.set(lane.id, []);
    for (const item of props.items) map.get(props.laneOf(item))?.push(item);
    return map;
  });

  const isCollapsed = (lane: SwimlaneLane) => overrides()[lane.id] ?? !!lane.collapsed;
  const toggle = (lane: SwimlaneLane) => setOverrides((o) => ({ ...o, [lane.id]: !isCollapsed(lane) }));

  return (
    <div class="swimlane-board" role="region" aria-label={props.label ?? 'Board'}>
      <For each={props.lanes}>
        {(lane) => {
          const laneItems = () => grouped().get(lane.id) ?? [];
          return (
            <section
              class={['swimlane-lane', { 'swimlane-lane--collapsed': isCollapsed(lane) }]}
              data-lane={lane.id}
              aria-label={lane.label}
            >
              <header class="swimlane-lane-head">
                <button
                  type="button"
                  class="swimlane-lane-toggle"
                  aria-expanded={isCollapsed(lane) ? 'false' : 'true'}
                  title={isCollapsed(lane) ? `Expand ${lane.label}` : `Collapse ${lane.label}`}
                  onClick={() => toggle(lane)}
                >
                  <span class="swimlane-lane-title">{lane.label}</span>
                </button>
                <Show when={lane.badge}>
                  <void-badge variant="outline" size="sm">{lane.badge}</void-badge>
                </Show>
                <span class="swimlane-lane-count" aria-label={`${laneItems().length} items`}>
                  {laneItems().length}
                </span>
              </header>
              <Show when={!isCollapsed(lane)}>
                <div class="swimlane-lane-body">
                  <Show when={laneItems().length > 0} fallback={<p class="swimlane-empty">{props.emptyLaneText ?? 'Empty'}</p>}>
                    <For each={laneItems()}>{(item) => <div class="swimlane-card">{props.renderCard(item)}</div>}</For>
                  </Show>
                </div>
              </Show>
            </section>
          );
        }}
      </For>
    </div>
  );
}
