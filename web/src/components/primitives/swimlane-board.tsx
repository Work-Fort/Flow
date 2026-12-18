// SPDX-License-Identifier: Apache-2.0
// Generic swimlane (kanban) board. Domain-agnostic: it knows nothing about
// Flow, only lanes, items, and how to place/render an item — so it can be
// upstreamed to @voidable/ui unchanged.
//
// Interim Voidable pattern until a Voidable board element ships upstream: each lane
// is a bordered `<void-card>` in a `<void-card-grid>`, its count a
// `<void-badge>`; `renderCard` returns the item card (usually a `<void-card>`).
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
    <void-card-grid role="region" aria-label={props.label ?? 'Board'}>
      <For each={props.lanes}>
        {(lane) => {
          const laneItems = () => grouped().get(lane.id) ?? [];
          const bodyId = `lane-${lane.id}`;
          return (
            <void-card variant="bordered" padding="sm" data-lane={lane.id} role="group" aria-label={lane.label}>
              <void-card-header>
                <void-card-title>{lane.label}</void-card-title>
                <void-actions>
                  <Show when={lane.badge}>
                    <void-badge variant="outline" size="sm">{lane.badge}</void-badge>
                  </Show>
                  <void-badge size="sm" data-lane-count>{laneItems().length}</void-badge>
                  <void-button
                    variant="ghost"
                    size="sm"
                    data-lane-toggle
                    aria-expanded={isCollapsed(lane) ? 'false' : 'true'}
                    aria-controls={bodyId}
                    aria-label={isCollapsed(lane) ? `Expand ${lane.label}` : `Collapse ${lane.label}`}
                    onClick={() => toggle(lane)}
                  >
                    {isCollapsed(lane) ? '▸' : '▾'}
                  </void-button>
                </void-actions>
              </void-card-header>
              <void-card-body id={bodyId}>
                <Show
                  when={!isCollapsed(lane)}
                  fallback={<span data-void-type="caption">Collapsed</span>}
                >
                  <Show
                    when={laneItems().length > 0}
                    fallback={<span data-void-type="caption">{props.emptyLaneText ?? 'Empty'}</span>}
                  >
                    <void-stack gap="tight">
                      <For each={laneItems()}>{(item) => props.renderCard(item)}</For>
                    </void-stack>
                  </Show>
                </Show>
              </void-card-body>
            </void-card>
          );
        }}
      </For>
    </void-card-grid>
  );
}
