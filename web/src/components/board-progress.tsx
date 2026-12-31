// SPDX-License-Identifier: Apache-2.0
// Progress of a board: a bar with "done/total done" and the items in progress,
// or, for a board's own page, one line with only the bar and "done/total done".
import { Show } from 'solid-js';
import type { Board } from '../stores/boards';

function Bar(props: { board: Board }) {
  const pct = () => (props.board.total === 0 ? 0 : Math.round((props.board.done / props.board.total) * 100));
  return (
    <void-progress
      size="sm"
      color={props.board.total > 0 && props.board.done === props.board.total ? 'success' : 'default'}
      value={pct()}
      max={100}
      aria-label={`${props.board.name} progress`}
    ></void-progress>
  );
}

export function BoardProgress(props: { board: Board }) {
  return (
    <void-stack gap="tight" data-progress={props.board.instance_id}>
      <Bar board={props.board} />
      <span data-void-type="caption">
        {props.board.done}/{props.board.total} done · {props.board.in_progress} in progress
        <Show when={props.board.excluded > 0}>{` · ${props.board.excluded} declined or superseded`}</Show>
      </span>
    </void-stack>
  );
}

/** The bar and "done/total done" side by side; the lanes show the rest. */
export function BoardProgressLine(props: { board: Board }) {
  return (
    <void-cluster gap="tight" data-progress={props.board.instance_id}>
      <div style={{ 'inline-size': '12rem' }}>
        <Bar board={props.board} />
      </div>
      <span data-void-type="caption">{props.board.done}/{props.board.total} done</span>
    </void-cluster>
  );
}
