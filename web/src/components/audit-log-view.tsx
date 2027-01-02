// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { createAuditStore, type AuditFilter } from '../stores/audit';
import type { Project } from '../stores/projects';
import { eventValue, listen } from '../lib/events';
import { zonedLocaleString } from '../lib/host-time-zone';

interface Props {
  project?: Project | null;
}

export function AuditLogView(props: Props) {
  const [filterWorkflow, setFilterWorkflow] = createSignal('');
  const [filterAgent, setFilterAgent] = createSignal('');
  const [filterType, setFilterType] = createSignal('');

  const filter = (): AuditFilter => ({
    project_id: props.project?.id,
    workflow_id: filterWorkflow() || undefined,
    agent_id: filterAgent() || undefined,
    event_type: filterType() || undefined,
    limit: 100,
  });

  const { events, refetch } = createAuditStore(filter);

  return (
    <>
      <void-page-head>
        <h1>Audit Log{props.project ? `: ${props.project.name}` : ''}</h1>
        <void-actions>
          <void-button variant="outline" size="sm" data-action="refresh" onClick={() => refetch()}>Refresh</void-button>
        </void-actions>
      </void-page-head>

      <void-toolbar label="Audit filters">
        <void-input
          size="sm"
          aria-label="Filter by workflow ID"
          placeholder="Filter by workflow ID"
          value={filterWorkflow()}
          ref={listen('void-input', (e: Event) => setFilterWorkflow(eventValue(e)))}
        ></void-input>
        <void-input
          size="sm"
          aria-label="Filter by agent ID"
          placeholder="Filter by agent ID"
          value={filterAgent()}
          ref={listen('void-input', (e: Event) => setFilterAgent(eventValue(e)))}
        ></void-input>
        <void-input
          size="sm"
          aria-label="Filter by event type"
          placeholder="Filter by event type"
          value={filterType()}
          ref={listen('void-input', (e: Event) => setFilterType(eventValue(e)))}
        ></void-input>
      </void-toolbar>

      <Show when={events.loading && !events()}>
        <void-skeleton shape="text" />
      </Show>
      <Show when={events.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load audit events</void-banner-description>
        </void-banner>
      </Show>
      <Show when={events()}>
        <Show
          when={(events() ?? []).length > 0}
          fallback={
            <void-empty bordered size="sm">
              <h3>No events found</h3>
              <p>Audit events will appear here as workflows run.</p>
            </void-empty>
          }
        >
          <void-rows>
            <For each={events()!}>
              {(event) => (
                <void-row>
                  <void-row-text>
                    <span>{zonedLocaleString(new Date(event.occurred_at))}</span>
                    <Show when={event.project || event.agent_id}>
                      <span data-void-type="caption">
                        {[event.project, event.agent_id].filter(Boolean).join(' · ')}
                      </span>
                    </Show>
                  </void-row-text>
                  <void-badge variant="outline">{event.type}</void-badge>
                </void-row>
              )}
            </For>
          </void-rows>
        </Show>
      </Show>
    </>
  );
}
