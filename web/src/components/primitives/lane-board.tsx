// SPDX-License-Identifier: Apache-2.0
// Generic lane board on top of `<void-board>`: named columns side by side,
// each with a heading, a count and its cards. Domain-agnostic for upstreaming.
import { createSignal, For, onCleanup, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';

/** A long lane scrolls its own cards once the board is this tall. */
const BOARD_HEIGHT = 'max(24rem, 75dvh)';

/** Width of the fade at an edge with more lanes behind it; wider than the gap
 *  between lanes, so the cut always shows. */
const FADE = '2.5rem';

/** Fades the edges of a board that has lanes scrolled out of view there. */
function edgeFade(edges: { start: boolean; end: boolean }): string | undefined {
  if (!edges.start && !edges.end) return undefined;
  const from = edges.start ? `transparent, #000 ${FADE}` : '#000';
  const to = edges.end ? `#000 calc(100% - ${FADE}), transparent` : '#000';
  return `linear-gradient(to right, ${from}, ${to})`;
}

/** Cards a lane draws at first, and adds at a time: a lane may hold thousands. */
const LANE_PAGE = 50;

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
  /** Shown in a lane without cards. */
  emptyText?: string;
  /** Heading level of the lanes; default 2. */
  level?: 2 | 4;
}

export function LaneBoard<T>(props: LaneBoardProps<T>) {
  const [expanded, setExpanded] = createSignal<Record<string, boolean>>({});
  const [limits, setLimits] = createSignal<Record<string, number>>({});
  const limit = (id: string) => limits()[id] ?? LANE_PAGE;
  const isCollapsed = (l: BoardLane) => !!l.collapsible && !expanded()[l.id];
  const isEmpty = () => props.lanes.every((l) => props.itemsOf(l.id).length === 0);

  // Which edges have lanes scrolled out of view. The observer also watches the
  // lanes, whose number and width change what there is to scroll.
  const [edges, setEdges] = createSignal({ start: false, end: false }, { equals: (a, b) => a.start === b.start && a.end === b.end });
  let board: HTMLElement | undefined;
  const measure = () => {
    if (!board) return;
    const { scrollLeft, scrollWidth, clientWidth } = board;
    // 1px of slack: scroll offsets are fractional on scaled displays.
    setEdges({ start: scrollLeft > 1, end: scrollLeft + clientWidth < scrollWidth - 1 });
  };
  const observer = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(measure);
  onCleanup(() => observer?.disconnect());

  return (
    <void-board
      ref={(el: HTMLElement) => {
        board = el;
        observer?.observe(el);
      }}
      onScroll={measure}
      data-more={[edges().start && 'start', edges().end && 'end'].filter(Boolean).join(' ') || undefined}
      role="group"
      aria-label={props.label}
      tabindex={isEmpty() ? 0 : undefined}
      style={{
        '--void-board-height': BOARD_HEIGHT,
        '--void-board-column-width': '16rem',
        '--void-board-column-gap': 'var(--void-gap-tight)',
        '--void-board-gap': 'var(--void-gap-inside)',
        'mask-image': edgeFade(edges()),
        // The lane the board snaps to rests clear of the fade.
        'scroll-padding-inline': FADE,
      }}
    >
      <For each={props.lanes} keyed={(l) => l.id}>{(l) => lane(l)}</For>
    </void-board>
  );

  function lane(l: () => BoardLane) {
    const items = () => props.itemsOf(l().id);
    return (
      <void-board-column ref={(el: HTMLElement) => observer?.observe(el)} data-lane={l().id} style={{ 'flex-basis': items().length === 0 || isCollapsed(l()) ? 'auto' : undefined }}>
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
          <Show when={items().length === 0 && props.emptyText}>
            <span data-void-type="caption" data-lane-empty="">{props.emptyText}</span>
          </Show>
          <For each={items().slice(0, limit(l().id))}>{(item) => props.card(item)}</For>
          <Show when={items().length > limit(l().id)}>
            <void-button
              variant="ghost"
              size="sm"
              data-lane-more=""
              onClick={() => setLimits((m) => ({ ...m, [l().id]: limit(l().id) + LANE_PAGE }))}
            >
              {items().length - limit(l().id)} more
            </void-button>
          </Show>
        </Show>
      </void-board-column>
    );
  }
}
