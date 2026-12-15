// SPDX-License-Identifier: Apache-2.0
import { DataTable, type DataTableColumn } from '../primitives/data-table';
import { DEFAULT_TABLE_COLUMNS, columnLabel, itemText, priorityColor } from '../../lib/item-columns';
import type { WorkspaceViewProps } from '../../lib/view-registry';
import type { WorkItem } from '../../stores/work-items';

/** Compact table honoring `table_columns`. */
export function ListView(props: WorkspaceViewProps) {
  const stepById = () => new Map(props.steps.map((s) => [s.id, s]));
  const stepName = (id: string) => stepById().get(id)?.name || id;

  const columns = (): DataTableColumn<WorkItem>[] => {
    const keys = props.config.table_columns ?? DEFAULT_TABLE_COLUMNS;
    const withTitle = keys.includes('title') ? keys : ['title', ...keys];
    return withTitle.map((key) => ({
      key,
      label: columnLabel(key),
      render: (item: WorkItem) => {
        if (key === 'title') {
          return (
            <button type="button" class="flow-link" on:click={() => props.openItem(item)}>
              {item.title || item.id}
            </button>
          );
        }
        if (key === 'step') {
          return (
            <void-badge size="sm" variant="outline" color={stepById().get(item.current_step_id)?.type === 'gate' ? 'notice' : 'default'}>
              {stepName(item.current_step_id)}
            </void-badge>
          );
        }
        if (key === 'priority') {
          return <void-badge size="sm" variant="outline" color={priorityColor(item.priority)}>{item.priority}</void-badge>;
        }
        return <span>{itemText(item, key, stepName)}</span>;
      },
    }));
  };

  // Sort by step position, then most recently updated.
  const rows = () => {
    const pos = new Map(props.steps.map((s) => [s.id, s.position]));
    return [...props.items].sort(
      (a, b) =>
        (pos.get(a.current_step_id) ?? 1e9) - (pos.get(b.current_step_id) ?? 1e9) ||
        b.updated_at.localeCompare(a.updated_at)
    );
  };

  return (
    <DataTable
      label={`${props.template.name} items`}
      columns={columns()}
      rows={rows()}
      rowKey={(i) => i.id}
      emptyText="No matching items"
    />
  );
}
