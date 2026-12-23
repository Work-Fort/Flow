// SPDX-License-Identifier: Apache-2.0
// Generic lane board on top of `<void-board>`: named columns side by side,
// each with a heading, a count and its cards. Domain-agnostic for upstreaming.
import { createSignal, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';

/** A long lane scrolls its own cards once the board is this tall. */
const BOARD_HEIGHT = 'max(24rem, 75dvh)';

export interface BoardLane {
  id: string;
  label: string;
  /** Short tag beside the count (e.g. "gate"). */
  badge?: string;
  /** Starts with its cards hidden behind a Show button. */
  collapsible?: boolean;
}

export interface LaneBoardProps<T> {
  label: string;
  lanes: BoardLane[];
  itemsOf: (laneId: string) => T[];
  card: (item: T) => JSX.Element;
  /** Heading level of the lanes; default 2. */
  level?: 2 | 4;
}

export function LaneBoard<T>(props: LaneBoardProps<T>) {
  const [expanded, setExpanded] = createSignal<Record<string, boolean>>({});
  const isCollapsed = (l: BoardLane) => !!l.collapsible && !expanded()[l.id];
  const isEmpty = () => props.lanes.every((l) => props.itemsOf(l.id).length === 0);

  return (
    <void-board
      role="group"
      aria-label={props.label}
      tabindex={isEmpty() ? 0 : undefined}
      style={{ '--void-board-height': BOARD_HEIGHT }}
    >
      <For each={props.lanes} keyed={(l) => l.id}>{(l) => lane(l)}</For>
    </void-board>
  );

  function lane(l: () => BoardLane) {
    const items = () => props.itemsOf(l().id);
    return (
      <void-board-column data-lane={l().id} style={{ 'flex-basis': items().length === 0 || isCollapsed(l()) ? 'auto' : undefined }}>
        <void-board-column-head>
          <Show when={props.level === 4} fallback={<h2>{l().label}</h2>}>
            <h4>{l().label}</h4>
          </Show>
          <span data-void-type="caption" data-lane-count="">{items().length}</span>
          <Show when={l().badge}>
            <void-badge variant="outline" size="sm">{l().badge}</void-badge>
          </Show>
          <Show when={l().collapsible && items().length > 0}>
            <void-actions>
              <void-button
                variant="ghost"
                size="sm"
                data-lane-toggle=""
                aria-expanded={isCollapsed(l()) ? 'false' : 'true'}
                aria-label={isCollapsed(l()) ? `Show the items of ${l().label}` : `Hide the items of ${l().label}`}
                onClick={() => setExpanded((e) => ({ ...e, [l().id]: isCollapsed(l()) }))}
              >
                {isCollapsed(l()) ? 'Show' : 'Hide'}
              </void-button>
            </void-actions>
          </Show>
        </void-board-column-head>
        <Show when={!isCollapsed(l())}>
          <For each={items()}>{(item) => props.card(item)}</For>
        </Show>
      </void-board-column>
    );
  }
}
