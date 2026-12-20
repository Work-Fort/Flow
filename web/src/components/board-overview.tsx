// SPDX-License-Identifier: Apache-2.0
// The status of a board at a glance, above its lanes: items per step, what
// is blocked by what, and who works on what. Everything comes from
// GET /v1/boards?instance_id=, not from the board's items.
import { createMemo, createSignal, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { BoardProgress } from './board-progress';
import { BoardStepCounts } from './board-step-counts';
import { ItemLink } from './primitives/item-link';
import type { ActiveItem, BlockedItem, Board } from '../stores/boards';

interface Props {
  board: Board;
  /** Display name of an assignee. */
  ownerName: (id: string) => string;
  itemHref: (item: { id: string }) => string;
  onOpenItem: (id: string) => void;
}

interface Owner {
  id: string;
  items: ActiveItem[];
}

/** Items in progress by who holds them, in order of first appearance. */
export function groupByOwner(items: ActiveItem[]): Owner[] {
  const owners = new Map<string, Owner>();
  for (const item of items) {
    const id = item.assigned_agent_id;
    if (!id) continue;
    const o = owners.get(id) ?? { id, items: [] };
    o.items.push(item);
    owners.set(id, o);
  }
  return [...owners.values()];
}

/** Rows shown before "Show all", so that the lanes stay in view. */
const ROWS = 3;

export function BoardOverview(props: Props) {
  const blocked = () => props.board.overview?.blocked ?? [];
  const owners = createMemo(() => groupByOwner(props.board.overview?.active ?? []));
  const unowned = () => (props.board.overview?.active ?? []).filter((i) => !i.assigned_agent_id);

  const link = (item: { id: string; title: string }) => (
    <ItemLink href={props.itemHref(item)} onOpen={() => props.onOpenItem(item.id)}>
      {item.title || item.id}
    </ItemLink>
  );

  return (
    <void-stack gap="tight" data-testid="board-overview">
      <BoardProgress board={props.board} />
      <BoardStepCounts board={props.board} />
      <Rows
        name="blocked"
        rows={blocked()}
        render={(item: BlockedItem) => (
          <>
            <void-state color="error">Blocked</void-state> {link(item)}
            {' by '}
            <For each={item.blockers}>{(b, i) => <>{i() > 0 ? ', ' : ''}{link(b)}</>}</For>
            <Show when={item.hidden_blocker}>
              {item.blockers.length > 0 ? ' and ' : ''}
              <span data-hidden-blocker="">an item you can't see</span>
            </Show>
          </>
        )}
      />
      <Rows
        name="unowned"
        rows={unowned()}
        render={(item: ActiveItem) => <><void-state color="warning">No owner</void-state> {link(item)}</>}
      />
      <Rows
        name="owners"
        rows={owners()}
        render={(o: Owner) => (
          <>
            <void-state color="info">{props.ownerName(o.id)}</void-state>{' '}
            <Show when={o.items.length === 1} fallback={`has ${o.items.length} items in progress`}>on {link(o.items[0])}</Show>
          </>
        )}
      />
    </void-stack>
  );
}

/** One line per row; more than a few are folded behind a button. */
function Rows<T>(props: { name: string; rows: T[]; render: (row: T) => JSX.Element }) {
  const [all, setAll] = createSignal(false);
  const shown = () => (all() ? props.rows : props.rows.slice(0, ROWS));
  return (
    <>
      <For each={shown()}>{(row) => <div data-overview={props.name}>{props.render(row)}</div>}</For>
      <Show when={props.rows.length > ROWS}>
        <void-actions>
          <void-button size="sm" variant="ghost" data-more={props.name} aria-expanded={all() ? 'true' : 'false'} onClick={() => setAll(!all())}>
            {all() ? 'Show fewer' : `${props.rows.length - ROWS} more ${LABELS[props.name] ?? ''}`.trim()}
          </void-button>
        </void-actions>
      </Show>
    </>
  );
}

const LABELS: Record<string, string> = { blocked: 'blocked', unowned: 'without an owner', owners: 'owners' };
