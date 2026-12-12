// SPDX-License-Identifier: GPL-2.0-only
import { For, Show } from 'solid-js';
import { createWorkItemsStore, type WorkItem } from '../stores/work-items';

interface Props {
  projectId: string;
  onSelect: (item: WorkItem) => void;
}

export function WorkItemList(props: Props) {
  const { workItems } = createWorkItemsStore(() => props.projectId);

  return (
    <div>
      <Show when={workItems.loading}>
        <void-stack gap="tight">
          <void-skeleton shape="text" />
          <void-skeleton shape="text" />
        </void-stack>
      </Show>
      <Show when={workItems.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load work items</void-banner-description>
        </void-banner>
      </Show>
      <Show when={workItems()}>
        <Show
          when={(workItems() ?? []).length > 0}
          fallback={
            <void-empty bordered size="sm">
              <h3>No work items</h3>
              <p>No work items for this project.</p>
            </void-empty>
          }
        >
          <void-rows>
            <For each={workItems()!}>
              {(item) => (
                <void-row>
                  <button type="button" class="flow-row-btn" on:click={() => props.onSelect(item)}>
                    <void-row-text>
                      <span>{item.title || item.id}</span>
                      <Show when={item.assigned_agent_id}>
                        <span class="flow-muted">{item.assigned_agent_id}</span>
                      </Show>
                    </void-row-text>
                    <Show when={item.current_step_id}>
                      <void-badge variant="outline">{item.current_step_id}</void-badge>
                    </Show>
                  </button>
                </void-row>
              )}
            </For>
          </void-rows>
        </Show>
      </Show>
    </div>
  );
}
