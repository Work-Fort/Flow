// SPDX-License-Identifier: GPL-2.0-only
import { For, Show } from 'solid-js';
import { createWorkItemHistoryStore, type WorkItem } from '../stores/work-items';

interface Props {
  item: WorkItem;
  onBack: () => void;
}

export function WorkItemDetail(props: Props) {
  const { history } = createWorkItemHistoryStore(() => props.item.id);

  return (
    <div>
      <void-button variant="ghost" on:click={props.onBack}>← Work Items</void-button>
      <h2>{props.item.title || props.item.id}</h2>

      <dl class="flow-dl">
        <dt>Step</dt>
        <dd>{props.item.current_step_id || '—'}</dd>
        <dt>Assigned</dt>
        <dd>{props.item.assigned_agent_id || '—'}</dd>
        <dt>Priority</dt>
        <dd>{props.item.priority || '—'}</dd>
        <dt>Updated</dt>
        <dd>{new Date(props.item.updated_at).toLocaleString()}</dd>
      </dl>

      <h3>Transition History</h3>
      <Show when={history.loading}>
        <void-skeleton shape="text" />
      </Show>
      <Show when={history()}>
        <Show
          when={(history() ?? []).length > 0}
          fallback={
            <void-empty bordered size="sm">
              <h3>No history yet</h3>
              <p>Transitions will appear here as this item moves through steps.</p>
            </void-empty>
          }
        >
          <void-rows>
            <For each={history()!}>
              {(entry) => (
                <void-row>
                  <void-row-text>
                    <span>{entry.from_step_id} → {entry.to_step_id}</span>
                    <Show when={entry.triggered_by}>
                      <span class="flow-muted">{entry.triggered_by}</span>
                    </Show>
                  </void-row-text>
                  <span class="flow-muted">{new Date(entry.timestamp).toLocaleString()}</span>
                </void-row>
              )}
            </For>
          </void-rows>
        </Show>
      </Show>
    </div>
  );
}
