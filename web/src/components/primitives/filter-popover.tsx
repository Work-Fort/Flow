// SPDX-License-Identifier: Apache-2.0
// Secondary filters behind one toolbar button that counts the active ones,
// and the removable chips that show them once applied.
import { For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { listen } from '../../lib/events';

interface PopoverProps {
  /** How many of the filters inside are set. */
  active: number;
  onClear: () => void;
  /** Of the button. */
  size?: 'sm' | 'lg';
  /** `<void-field>`s, one per filter. */
  children: JSX.Element;
}

export function FilterPopover(props: PopoverProps) {
  return (
    <void-popover align="end" data-filters="">
      <void-popover-trigger>
        <void-button size={props.size ?? 'sm'} variant="outline" data-action="filters">
          {props.active > 0 ? `Filters (${props.active})` : 'Filters'}
        </void-button>
      </void-popover-trigger>
      <void-popover-content style={{ 'inline-size': 'min(24rem, calc(100vw - 2rem))', 'max-inline-size': 'none', 'text-align': 'start', 'max-block-size': '75dvh', 'overflow-y': 'auto' }}>
        <void-stack gap="inside">
          <strong>Filter work items</strong>
          {props.children}
          <Show when={props.active > 0}>
            <void-actions justify="end">
              <void-button size="sm" variant="outline" data-action="clear-popover-filters" onClick={() => props.onClear()}>
                Clear filters
              </void-button>
            </void-actions>
          </Show>
        </void-stack>
      </void-popover-content>
    </void-popover>
  );
}

export interface Chip<K extends string = string> {
  key: K;
  label: string;
}

interface ChipsProps<K extends string> {
  chips: Chip<K>[];
  onRemove: (key: K) => void;
  onClear: () => void;
}

/** The applied filters, one chip each; nothing while there are none. */
export function FilterChips<K extends string>(props: ChipsProps<K>) {
  return (
    <Show when={props.chips.length > 0}>
      <void-actions role="group" aria-label="Active filters" data-chips="">
        <For each={props.chips} keyed={(c) => c.key}>
          {(chip) => (
            <void-tag
              removable
              size="sm"
              color="info"
              data-chip={chip().key}
              ref={listen('void-remove', (e: Event) => {
                // Solid owns the chip list: keep the tag and drop the filter instead.
                e.preventDefault();
                props.onRemove(chip().key);
              })}
            >
              {chip().label}
            </void-tag>
          )}
        </For>
        <void-button variant="outline" size="sm" data-action="clear-filters" onClick={() => props.onClear()}>
          Clear filters
        </void-button>
      </void-actions>
    </Show>
  );
}
