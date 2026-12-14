// SPDX-License-Identifier: Apache-2.0
import { For, Show } from 'solid-js';
import { SwimlaneBoard } from '../primitives/swimlane-board';
import { DEFAULT_CARD_FIELDS, columnLabel, itemText, priorityColor } from '../../lib/item-columns';
import type { WorkspaceViewProps } from '../../lib/view-registry';
import type { WorkItem } from '../../stores/work-items';

/** Step swimlanes: one lane per template step, ordered by position. */
export function KanbanView(props: WorkspaceViewProps) {
  const collapsed = () => new Set(props.config.collapsed_steps ?? []);
  const lanes = () =>
    props.steps.map((s) => ({
      id: s.id,
      label: s.name || s.key,
      badge: s.type,
      collapsed: collapsed().has(s.id) || collapsed().has(s.key),
    }));
  const cardFields = () => props.config.card_fields ?? DEFAULT_CARD_FIELDS;

  return (
    <SwimlaneBoard
      label={`${props.template.name} board`}
      lanes={lanes()}
      items={props.items}
      laneOf={(i: WorkItem) => i.current_step_id}
      emptyLaneText="No items"
      renderCard={(item: WorkItem) => (
        <article class="flow-card">
          <button type="button" class="flow-link" on:click={() => props.openItem(item)}>
            {item.title || item.id}
          </button>
          <div class="flow-card-meta">
            <For each={cardFields()}>
              {(key) => (
                <Show when={key === 'priority'} fallback={
                  <Show when={itemText(item, key) !== '—'}>
                    <span class="flow-muted" title={columnLabel(key)}>{itemText(item, key)}</span>
                  </Show>
                }>
                  <void-badge size="sm" variant="outline" color={priorityColor(item.priority)}>{item.priority}</void-badge>
                </Show>
              )}
            </For>
          </div>
        </article>
      )}
    />
  );
}
