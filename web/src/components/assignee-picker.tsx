// SPDX-License-Identifier: Apache-2.0
// Assignee controls backed by the Hive principal directory (GET
// /v1/principals): people and agents grouped as Humans and Agents, showing
// their display name and @username and submitting the canonical principal.
// Without a reachable directory they fall back to free text.
import { createMemo, For, Show } from 'solid-js';
import { eventValue, listen } from '../lib/events';
import { createResource } from '../lib/resource';
import {
  findPrincipal,
  groupPrincipals,
  loadPrincipals,
  principalName,
  type Principal,
  type PrincipalDirectory,
} from '../stores/principals';

/** The shared principal directory as a resource (loaded once per page). */
export function usePrincipals() {
  const [directory] = createResource<PrincipalDirectory>(loadPrincipals);
  return directory;
}

function optionLabel(p: Principal): string {
  const name = principalName(p);
  return p.username && name !== `@${p.username}` ? `${name} (@${p.username})` : name;
}

interface PickerProps {
  value: string;
  onChange: (principal: string) => void;
  directory: PrincipalDirectory | undefined;
  disabled?: boolean;
  name?: string;
  size?: 'sm' | 'md';
  placeholder?: string;
}

/**
 * Editable assignee: a combobox of Humans and Agents that also takes typed
 * text (a username or principal), or a plain text field without a directory.
 */
export function AssigneePicker(props: PickerProps) {
  const groups = createMemo(() => groupPrincipals(props.directory?.principals));
  const available = () => !!props.directory?.available;
  // Values that are no option's principal (a username, an unknown ID) get an
  // option of their own so the combobox can show them.
  const known = () => [...groups().humans, ...groups().agents].some((p) => p.principal === props.value);
  return (
    <Show
      when={available()}
      fallback={
        <void-input
          name={props.name ?? 'assigned_agent_id'}
          size={props.size}
          placeholder={props.placeholder ?? 'Unassigned (username or principal)'}
          value={props.value}
          disabled={props.disabled}
          data-assignee-fallback=""
          ref={listen('void-input', (e: Event) => props.onChange(eventValue(e).trim()))}
        ></void-input>
      }
    >
      <void-combobox
        name={props.name ?? 'assigned_agent_id'}
        size={props.size}
        allow-custom
        placeholder={props.placeholder ?? 'Unassigned — search people and agents'}
        value={props.value}
        disabled={props.disabled}
        data-assignee-picker=""
        ref={listen('void-change', (e: Event) => props.onChange(eventValue(e).trim()))}
      >
        <void-combobox-content>
          <Show when={props.value && !known()}>
            <void-option value={props.value}>{props.value}</void-option>
          </Show>
          <Show when={groups().humans.length > 0}>
            <void-option-group data-group="humans">
              <void-option-group-label>Humans</void-option-group-label>
              <For each={groups().humans}>{(p) => <void-option value={p.principal}>{optionLabel(p)}</void-option>}</For>
            </void-option-group>
          </Show>
          <Show when={groups().agents.length > 0}>
            <void-option-group data-group="agents">
              <void-option-group-label>Agents</void-option-group-label>
              <For each={groups().agents}>{(p) => <void-option value={p.principal}>{optionLabel(p)}</void-option>}</For>
            </void-option-group>
          </Show>
        </void-combobox-content>
      </void-combobox>
    </Show>
  );
}

interface FilterProps {
  value: string;
  onChange: (assignee: string) => void;
  directory: PrincipalDirectory | undefined;
}

/**
 * Assignee facet of the issue filter: anyone, me, unassigned, or a person or
 * agent. Without a directory a text field takes a username instead.
 */
export function AssigneeFilter(props: FilterProps) {
  const groups = createMemo(() => groupPrincipals(props.directory?.principals));
  const available = () => !!props.directory?.available;
  const special = (v: string) => v === '' || v === 'me' || v === 'unassigned';
  const custom = () => !special(props.value) && !findPrincipal(props.directory?.principals, props.value);
  return (
    <>
      <void-select size="sm" aria-label="Assignee filter">
        <select
          name="assignee"
          data-filter="assignee"
          value={special(props.value) || !custom() || available() ? props.value : ''}
          onChange={(e: Event) => props.onChange((e.target as HTMLSelectElement).value)}
        >
          <option value="" selected={props.value === ''}>Any assignee</option>
          <option value="me" selected={props.value === 'me'}>Me</option>
          <option value="unassigned" selected={props.value === 'unassigned'}>Unassigned</option>
          <Show when={available() && custom()}>
            <option value={props.value} selected>{props.value}</option>
          </Show>
          <Show when={groups().humans.length > 0}>
            <optgroup label="Humans" data-group="humans">
              <For each={groups().humans}>
                {(p) => <option value={p.principal} selected={p.principal === props.value}>{optionLabel(p)}</option>}
              </For>
            </optgroup>
          </Show>
          <Show when={groups().agents.length > 0}>
            <optgroup label="Agents" data-group="agents">
              <For each={groups().agents}>
                {(p) => <option value={p.principal} selected={p.principal === props.value}>{optionLabel(p)}</option>}
              </For>
            </optgroup>
          </Show>
        </select>
      </void-select>
      <Show when={props.directory && !available()}>
        <void-input
          size="sm"
          aria-label="Assignee username"
          placeholder="Assignee username"
          data-assignee-fallback=""
          value={special(props.value) ? '' : props.value}
          ref={listen('void-change', (e: Event) => props.onChange(eventValue(e).trim()))}
        ></void-input>
      </Show>
    </>
  );
}
