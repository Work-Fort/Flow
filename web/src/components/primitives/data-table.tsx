// SPDX-License-Identifier: Apache-2.0
// Generic data table on top of <void-table>. Domain-agnostic for upstreaming.
import { For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';

export interface DataTableColumn<T> {
  key: string;
  label: string;
  render: (row: T) => JSX.Element;
}

export interface DataTableProps<T> {
  columns: DataTableColumn<T>[];
  rows: T[];
  rowKey: (row: T) => string;
  emptyText?: string;
  label?: string;
}

export function DataTable<T>(props: DataTableProps<T>) {
  return (
    <void-table hoverable compact stack="" scrollable aria-label={props.label ?? 'Table'}>
      <table>
        <thead>
          <tr>
            <For each={props.columns}>{(c) => <th scope="col" data-key={c.key}>{c.label}</th>}</For>
          </tr>
        </thead>
        <tbody>
          <Show
            when={props.rows.length > 0}
            fallback={
              <tr>
                <td colspan={Math.max(props.columns.length, 1)}>
                  <span data-void-type="caption">{props.emptyText ?? 'No rows'}</span>
                </td>
              </tr>
            }
          >
            <For each={props.rows}>
              {(row) => (
                <tr data-row={props.rowKey(row)}>
                  <For each={props.columns}>{(c) => <td data-label={c.label}>{c.render(row)}</td>}</For>
                </tr>
              )}
            </For>
          </Show>
        </tbody>
      </table>
    </void-table>
  );
}
