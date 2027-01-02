// SPDX-License-Identifier: Apache-2.0
// The three-dots menu that ends a row of controls: a row shows its one to three
// essential controls and keeps the others here. Destructive actions always
// come last, below a separator, whatever order they are given in.
import { createMemo, For, Show } from 'solid-js';
import { listen } from '../../lib/events';

export interface OverflowAction {
  /** Names the action (`data-action`). */
  id: string;
  label: string;
  onSelect: () => void;
  disabled?: boolean;
  destructive?: boolean;
  title?: string;
  /** The transition the action makes, if any (`data-transition`). */
  transition?: string;
}

interface Props {
  actions: OverflowAction[];
  size?: 'sm' | 'md';
  disabled?: boolean;
  /** A border like the buttons beside it; without one by default. */
  variant?: 'ghost' | 'outline';
  /** Says what the actions are for where a page has many of these menus. */
  label?: string;
}

export function OverflowMenu(props: Props) {
  const safe = createMemo(() => props.actions.filter((a) => !a.destructive));
  const destructive = createMemo(() => props.actions.filter((a) => a.destructive));

  // By index: an action that changes keeps its element, so the open menu keeps focus.
  const items = (list: () => OverflowAction[]) => (
    <For each={list()} keyed={false}>
      {(a) => (
        <void-dropdown-menu-item
          value={a().id}
          data-action={a().id}
          data-transition={a().transition}
          title={a().title}
          disabled={a().disabled || undefined}
          destructive={a().destructive || undefined}
          ref={listen('void-select', () => {
            if (!a().disabled) a().onSelect();
          })}
        >
          {a().label}
        </void-dropdown-menu-item>
      )}
    </For>
  );

  return (
    <Show when={props.actions.length > 0}>
      <void-dropdown-menu align="end" data-overflow="">
        <void-dropdown-menu-trigger>
          <void-button
            variant={props.variant ?? 'ghost'}
            size={props.size}
            data-action="more"
            aria-label={props.label ?? 'More actions'}
            title="More actions"
            disabled={props.disabled}
          >
            <svg viewBox="0 0 24 24" width="20" height="20" fill="currentColor" aria-hidden="true">
              <circle cx="5" cy="12" r="2" />
              <circle cx="12" cy="12" r="2" />
              <circle cx="19" cy="12" r="2" />
            </svg>
          </void-button>
        </void-dropdown-menu-trigger>
        <void-dropdown-menu-content>
          {items(safe)}
          <Show when={safe().length > 0 && destructive().length > 0}>
            <void-dropdown-menu-separator></void-dropdown-menu-separator>
          </Show>
          {items(destructive)}
        </void-dropdown-menu-content>
      </void-dropdown-menu>
    </Show>
  );
}
