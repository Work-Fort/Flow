// SPDX-License-Identifier: Apache-2.0
// All boards (/flow/boards): every active workflow instance the user may
// read, grouped by project, with its progress and item counts per step.
import { createMemo, For, Show } from 'solid-js';
import { BoardProgress } from './board-progress';
import { DataTable, type DataTableColumn } from './primitives/data-table';
import { ItemLink } from './primitives/item-link';
import { formatShortDateTime } from '../lib/datetime';
import { eventValue, listen } from '../lib/events';
import { createResource } from '../lib/resource';
import { boardsAPI, type Board } from '../stores/boards';

interface Props {
  /** Search by board name; kept in the URL by the shell. */
  query: string;
  onQueryChange: (q: string) => void;
  boardHref: (instanceId: string) => string;
  onOpenBoard: (instanceId: string) => void;
}

interface Group {
  id: string;
  name: string;
  boards: Board[];
}

/** Groups boards by project, in the given order; boards without one go last. */
export function groupBoards(boards: Board[], query: string): Group[] {
  const q = query.trim().toLowerCase();
  const groups = new Map<string, Group>();
  for (const b of boards) {
    if (q && !b.name.toLowerCase().includes(q)) continue;
    const id = b.project_id ?? '';
    const g = groups.get(id) ?? { id, name: id ? b.project_name || id : 'No project', boards: [] };
    g.boards.push(b);
    groups.set(id, g);
  }
  return [...groups.values()].sort((a, b) => Number(!a.id) - Number(!b.id));
}

export function BoardsView(props: Props) {
  const [boards, { refetch }] = createResource(boardsAPI.list);
  const groups = createMemo(() => groupBoards(boards() ?? [], props.query));

  const columns: DataTableColumn<Board>[] = [
    {
      key: 'name',
      label: 'Board',
      stack: 'title',
      render: (b) => (
        <ItemLink href={props.boardHref(b.instance_id)} onOpen={() => props.onOpenBoard(b.instance_id)}>
          {b.name}
        </ItemLink>
      ),
    },
    { key: 'progress', label: 'Progress', render: (b) => <BoardProgress board={b} /> },
    {
      key: 'steps',
      label: 'Items per step',
      render: (b) => (
        <Show when={b.steps.some((s) => s.count > 0)} fallback={<span data-void-type="caption">No items</span>}>
          <span data-void-type="caption">
            <For each={b.steps.filter((s) => s.count > 0)}>
              {(s, i) => (
                <>
                  {i() > 0 ? ' · ' : ''}
                  <span data-step={s.id}>{s.name || s.key} {s.count}</span>
                </>
              )}
            </For>
          </span>
        </Show>
      ),
    },
    {
      key: 'updated',
      label: 'Last update',
      render: (b) => <time datetime={b.updated_at} data-void-type="caption">{formatShortDateTime(b.updated_at)}</time>,
    },
  ];

  return (
    <>
      <void-page-head>
        <h1>Boards</h1>
        <p>Every active workflow you can read, with its progress.</p>
        <void-actions>
          <void-button variant="ghost" size="sm" data-action="refresh" onClick={() => void refetch()}>
            Refresh
          </void-button>
        </void-actions>
      </void-page-head>
      <void-toolbar label="Board filters">
        <void-input
          type="search"
          size="sm"
          aria-label="Search boards"
          placeholder="Search boards…"
          value={props.query}
          ref={listen('void-input', (e: Event) => props.onQueryChange(eventValue(e)))}
        ></void-input>
      </void-toolbar>

      <Show when={boards.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load boards</void-banner-description>
        </void-banner>
      </Show>
      <Show when={boards.loading && !boards()}>
        <void-stack gap="tight">
          <void-skeleton shape="text" />
          <void-skeleton shape="text" />
        </void-stack>
      </Show>
      <Show when={boards() && groups().length === 0}>
        <void-empty bordered size="sm">
          <h3>{boards()!.length === 0 ? 'No boards' : 'No matching boards'}</h3>
          <p>{boards()!.length === 0 ? 'There is no active workflow you can read.' : 'No board name matches the search.'}</p>
        </void-empty>
      </Show>
      <For each={groups()}>
        {(g) => (
          <void-section data-project={g.id}>
            <void-section-head>
              <h2>{g.name}</h2>
              <span data-void-type="label">{g.boards.length} {g.boards.length === 1 ? 'board' : 'boards'}</span>
            </void-section-head>
            <DataTable label={`${g.name} boards`} columns={columns} rows={g.boards} rowKey={(b) => b.instance_id} />
          </void-section>
        )}
      </For>
    </>
  );
}
