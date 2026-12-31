// SPDX-License-Identifier: Apache-2.0
// A priority: only the ones that should stand out are a coloured badge, the
// others are plain grey text.
import { Show } from 'solid-js';
import { priorityColor } from '../lib/item-columns';

export function PriorityLabel(props: { priority: string }) {
  return (
    <Show when={priorityColor(props.priority)} fallback={<span data-void-type="caption" data-priority="">{props.priority}</span>}>
      {(color) => <void-badge size="sm" variant="outline" color={color()} data-priority="">{props.priority}</void-badge>}
    </Show>
  );
}
