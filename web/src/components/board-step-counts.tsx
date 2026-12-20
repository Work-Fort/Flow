// SPDX-License-Identifier: Apache-2.0
// "Queued 2 · In Progress 1": the items of a board at each step that has any.
import { For, Show } from 'solid-js';
import type { Board } from '../stores/boards';

export function BoardStepCounts(props: { board: Board }) {
  const steps = () => props.board.steps.filter((s) => s.count > 0);
  return (
    <span data-void-type="caption" data-step-counts="">
      <Show when={steps().length > 0} fallback="No items">
        <For each={steps()}>
          {(s, i) => (
            <>
              {i() > 0 ? ' · ' : ''}
              <span data-step={s.id}>{s.name || s.key} {s.count}</span>
            </>
          )}
        </For>
      </Show>
    </span>
  );
}
