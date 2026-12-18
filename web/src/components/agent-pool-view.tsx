// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { createAgentsStore, type AgentFilter } from '../stores/agents';
import { eventValue, listen } from '../lib/events';

export function AgentPoolView() {
  const [filterAssigned, setFilterAssigned] = createSignal<boolean | undefined>(undefined);
  const [filterRole, setFilterRole] = createSignal('');
  const [filterProject, setFilterProject] = createSignal('');

  const filter = (): AgentFilter => ({
    assigned: filterAssigned(),
    role: filterRole() || undefined,
    project: filterProject() || undefined,
  });

  const { agents } = createAgentsStore(filter);

  function leaseCountdown(expiresAt: string | null | undefined): string {
    if (!expiresAt) return '—';
    const diff = new Date(expiresAt).getTime() - Date.now();
    if (diff <= 0) return 'expired';
    const s = Math.floor(diff / 1000);
    const m = Math.floor(s / 60);
    return m > 0 ? `${m}m ${s % 60}s` : `${s}s`;
  }

  return (
    <>
      <void-page-head>
        <h1>Agent Pool</h1>
      </void-page-head>

      <void-toolbar label="Agent filters">
        <void-select size="sm" aria-label="Assignment filter">
          <select
            value={filterAssigned() === undefined ? '' : String(filterAssigned())}
            onChange={(e: Event) => {
              const v = (e.target as HTMLSelectElement).value;
              setFilterAssigned(v === '' ? undefined : v === 'true');
            }}
          >
            <option value="">Any assignment</option>
            <option value="true">Claimed</option>
            <option value="false">Idle</option>
          </select>
        </void-select>
        <void-input
          size="sm"
          aria-label="Filter by role"
          placeholder="Filter by role"
          value={filterRole()}
          ref={listen('void-input', (e: Event) => setFilterRole(eventValue(e)))}
        ></void-input>
        <void-input
          size="sm"
          aria-label="Filter by project"
          placeholder="Filter by project"
          value={filterProject()}
          ref={listen('void-input', (e: Event) => setFilterProject(eventValue(e)))}
        ></void-input>
      </void-toolbar>

      <Show when={agents.loading && !agents()}>
        <void-skeleton shape="text" />
      </Show>
      <Show when={agents.error}>
        <void-banner color="error">
          <void-banner-description>Failed to load agents</void-banner-description>
        </void-banner>
      </Show>
      <Show when={agents()}>
        <Show
          when={(agents() ?? []).length > 0}
          fallback={
            <void-empty bordered size="sm">
              <h3>No agents found</h3>
              <p>Try adjusting the filters or check Hive pool status.</p>
            </void-empty>
          }
        >
          <void-rows>
            <For each={agents()!}>
              {(agent) => (
                <void-row>
                  <void-row-text>
                    <span>{agent.name ?? agent.id}</span>
                    <Show when={agent.assigned}>
                      <span data-void-type="caption">
                        {agent.current_project} · {agent.current_role} · {leaseCountdown(agent.lease_expires_at)}
                      </span>
                    </Show>
                    <Show when={!agent.assigned && agent.model}>
                      <span data-void-type="caption">{agent.model}</span>
                    </Show>
                  </void-row-text>
                  <void-badge color={agent.assigned ? 'info' : 'default'} variant="outline">
                    {agent.assigned ? 'Claimed' : 'Idle'}
                  </void-badge>
                </void-row>
              )}
            </For>
          </void-rows>
        </Show>
      </Show>
    </>
  );
}
