// SPDX-License-Identifier: Apache-2.0
// Generic single-select filter with optional counts. Domain-agnostic.
// A `<void-segmented-control>` (radio-group semantics: exactly one option is
// always selected), each option carrying its count in a `<void-badge>`.
import { For, Show } from 'solid-js';
import { eventValue, listen } from '../../lib/events';

export interface FilterPill {
  id: string;
  label: string;
  count?: number;
}

export interface FilterPillsProps {
  options: FilterPill[];
  value: string;
  onChange: (id: string) => void;
  label?: string;
}

export function FilterPills(props: FilterPillsProps) {
  return (
    <void-segmented-control
      size="sm"
      aria-label={props.label ?? 'Filter'}
      value={props.value}
      ref={listen('void-change', (e: Event) => {
        const v = eventValue(e);
        if (v) props.onChange(v);
      })}
    >
      <For each={props.options}>
        {(o) => (
          <void-segmented-control-item value={o.id} data-pill={o.id}>
            <span>
              {o.label}
              <Show when={o.count !== undefined}>
                {' '}
                <void-badge size="sm" variant="outline">{o.count}</void-badge>
              </Show>
            </span>
          </void-segmented-control-item>
        )}
      </For>
    </void-segmented-control>
  );
}
