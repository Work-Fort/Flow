// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { createAgentsStore, type AgentFilter } from '../stores/agents';
import { listen } from '../lib/events';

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

  function inputVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLInputElement).value;
  }

  function selectVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLSelectElement).value;
  }

  function leaseCountdown(expiresAt: string | null | undefined): string {
    if (!expiresAt) return '—';
    const diff = new Date(expiresAt).getTime() - Date.now();
    if (diff <= 0) return 'expired';
    const s = Math.floor(diff / 1000);
    const m = Math.floor(s / 60);
    return m > 0 ? `${m}m ${s % 60}s` : `${s}s`;
  }

  return (
    <div>
      <h2>Agent Pool</h2>

      <div class="flow-filters">
        <void-select
          aria-label="Assignment filter"
          value={filterAssigned() === undefined ? '' : String(filterAssigned())}
          ref={listen('void-change', (e: Event) => {
            const v = selectVal(e);
            setFilterAssigned(v === '' ? undefined : v === 'true');
          })}
        >
          <select
            aria-label="Assignment filter"
            value={filterAssigned() === undefined ? '' : String(filterAssigned())}
            onChange={(e: Event) => {
              const v = selectVal(e);
              setFilterAssigned(v === '' ? undefined : v === 'true');
            }}
          >
            <option value="">Any assignment</option>
            <option value="true">Claimed</option>
            <option value="false">Idle</option>
          </select>
        </void-select>
        <void-input
          aria-label="Filter by role"
          placeholder="Filter by role"
          value={filterRole()}
          ref={listen('void-input', (e: Event) => setFilterRole(inputVal(e)))}
          onInput={(e: Event) => setFilterRole(inputVal(e))}
        />
        <void-input
          aria-label="Filter by project"
          placeholder="Filter by project"
          value={filterProject()}
          ref={listen('void-input', (e: Event) => setFilterProject(inputVal(e)))}
          onInput={(e: Event) => setFilterProject(inputVal(e))}
        />
      </div>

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
                      <span class="flow-muted">
                        {agent.current_project} · {agent.current_role} · {leaseCountdown(agent.lease_expires_at)}
                      </span>
                    </Show>
                    <Show when={!agent.assigned && agent.model}>
                      <span class="flow-muted">{agent.model}</span>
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
    </div>
  );
}
