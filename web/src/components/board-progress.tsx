// SPDX-License-Identifier: Apache-2.0
// Progress of a board: a bar with "done/total done" and the items in progress.
import { Show } from 'solid-js';
import type { Board } from '../stores/boards';

export function BoardProgress(props: { board: Board }) {
  const pct = () => (props.board.total === 0 ? 0 : Math.round((props.board.done / props.board.total) * 100));
  return (
    <void-stack gap="tight" data-progress={props.board.instance_id}>
      <void-progress
        size="sm"
        color={props.board.total > 0 && props.board.done === props.board.total ? 'success' : 'default'}
        value={pct()}
        max={100}
        aria-label={`${props.board.name} progress`}
      ></void-progress>
      <span data-void-type="caption">
        {props.board.done}/{props.board.total} done · {props.board.in_progress} in progress
        <Show when={props.board.excluded > 0}>{` · ${props.board.excluded} declined or superseded`}</Show>
      </span>
    </void-stack>
  );
}
