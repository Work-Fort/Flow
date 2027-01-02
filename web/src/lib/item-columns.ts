// SPDX-License-Identifier: Apache-2.0
// Maps `card_fields` / `table_columns` keys to work item values. Core item
// properties are addressed by name; anything else (or `fields.<key>`) is
// read from the item's free-form `fields` object.
import { formatFieldValue } from './fields';
import { zonedLocaleString } from './host-time-zone';
import type { WorkItem } from '../stores/work-items';

export const CORE_COLUMNS: Record<string, string> = {
  id: 'ID',
  title: 'Title',
  step: 'Step',
  priority: 'Priority',
  tags: 'Tags',
  assigned_agent_id: 'Assignee',
  assignee: 'Assignee',
  created_at: 'Created',
  updated_at: 'Updated',
};

export const DEFAULT_TABLE_COLUMNS = ['title', 'step', 'priority', 'assigned_agent_id', 'updated_at'];
export const DEFAULT_CARD_FIELDS = ['priority', 'assigned_agent_id'];

export function columnLabel(key: string): string {
  if (CORE_COLUMNS[key]) return CORE_COLUMNS[key];
  const bare = key.startsWith('fields.') ? key.slice('fields.'.length) : key;
  return bare.replace(/_/g, ' ').replace(/^\w/, (c) => c.toUpperCase());
}

export function itemValue(item: WorkItem, key: string): unknown {
  switch (key) {
    case 'id':
    case 'title':
    case 'priority':
    case 'tags':
    case 'created_at':
    case 'updated_at':
      return item[key];
    case 'assignee':
    case 'assigned_agent_id':
      return item.assigned_agent_id;
    case 'step':
      return item.current_step_id;
  }
  const bare = key.startsWith('fields.') ? key.slice('fields.'.length) : key;
  return item.fields?.[bare];
}

export function itemText(item: WorkItem, key: string, stepName?: (id: string) => string): string {
  if (key === 'step' && stepName) return stepName(item.current_step_id);
  const v = itemValue(item, key);
  if ((key === 'created_at' || key === 'updated_at') && typeof v === 'string') {
    const d = new Date(v);
    return Number.isNaN(d.getTime()) ? v : zonedLocaleString(d);
  }
  return formatFieldValue(v);
}

/** A priority as it is shown. */
export const priorityName = (p: string): string => p.charAt(0).toUpperCase() + p.slice(1);

/** Badge colour of a priority that should stand out; the others have none. */
export function priorityColor(p: string): 'error' | 'warning' | undefined {
  switch (p) {
    case 'critical':
      return 'error';
    case 'high':
      return 'warning';
    default:
      return undefined;
  }
}

/** Case-insensitive search over id, title, description, assignee and field values. */
export function matchesQuery(item: WorkItem, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  const hay = [item.id, item.title, item.description, item.assigned_agent_id ?? '', item.priority, ...(item.tags ?? []), JSON.stringify(item.fields ?? {})]
    .join('\n')
    .toLowerCase();
  return hay.includes(q);
}
