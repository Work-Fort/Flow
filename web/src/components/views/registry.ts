// SPDX-License-Identifier: Apache-2.0
import { createViewRegistry } from '../../lib/view-registry';
import { KanbanView } from './kanban-view';
import { ListView } from './list-view';

/**
 * The workspace's default view registry. v1 ships `kanban` and `list`;
 * future layouts (`queue`, `inbox`, `approvals`) register here without
 * touching the shell or the detail view.
 */
export const defaultViewRegistry = createViewRegistry([
  { id: 'kanban', label: 'Board', component: KanbanView },
  { id: 'list', label: 'List', component: ListView },
]);
