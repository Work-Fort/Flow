// SPDX-License-Identifier: Apache-2.0
// Generic single-select pill group (segmented filter). Domain-agnostic.
import { For, Show } from 'solid-js';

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
    <div class="filter-pills" role="group" aria-label={props.label ?? 'Filter'}>
      <For each={props.options}>
        {(o) => (
          <button
            type="button"
            class={['filter-pill', { 'filter-pill--active': props.value === o.id }]}
            aria-pressed={props.value === o.id ? 'true' : 'false'}
            data-pill={o.id}
            onClick={() => props.onChange(o.id)}
          >
            <span>{o.label}</span>
            <Show when={o.count !== undefined}>
              <span class="filter-pill-count">{o.count}</span>
            </Show>
          </button>
        )}
      </For>
    </div>
  );
}
