// SPDX-License-Identifier: Apache-2.0
// Assignee controls backed by the Hive principal directory (GET
// /v1/principals): people and agents grouped as Humans and Agents, showing
// their display name and @username and submitting the canonical principal.
// Without a reachable directory they fall back to free text.
import { createMemo, For, Show } from 'solid-js';
import { eventValue, listen } from '../lib/events';
import { createResource } from '../lib/resource';
import {
  assigneeLabel,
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

/**
 * People and agents as the grouped options of a combobox. The `chosen` one has
 * its name alone as its label, which is what the closed field shows; the others
 * keep their @username in it, so typing one finds them.
 */
function PrincipalOptions(props: { groups: ReturnType<typeof groupPrincipals>; chosen?: string }) {
  const option = (p: Principal) => (
    <void-option value={p.principal} label={p.principal === props.chosen ? principalName(p) : undefined}>{optionLabel(p)}</void-option>
  );
  return (
    <>
      <Show when={props.groups.humans.length > 0}>
        <void-option-group data-group="humans">
          <void-option-group-label>Humans</void-option-group-label>
          <For each={props.groups.humans}>{option}</For>
        </void-option-group>
      </Show>
      <Show when={props.groups.agents.length > 0}>
        <void-option-group data-group="agents">
          <void-option-group-label>Agents</void-option-group-label>
          <For each={props.groups.agents}>{option}</For>
        </void-option-group>
      </Show>
    </>
  );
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
        placeholder={props.placeholder ?? 'Unassigned. Search people and agents'}
        value={props.value}
        disabled={props.disabled}
        data-assignee-picker=""
        ref={listen('void-change', (e: Event) => props.onChange(eventValue(e).trim()))}
      >
        <void-combobox-content>
          <Show when={props.value && !known()}>
            <void-option value={props.value} label={assigneeLabel(props.directory?.principals, props.value)}>{props.value}</void-option>
          </Show>
          <PrincipalOptions groups={groups()} chosen={props.value} />
        </void-combobox-content>
      </void-combobox>
    </Show>
  );
}

/** Option that clears the filter: an option needs a value of its own. */
const ANYONE = 'any';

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
    <void-field label="Assignee">
      <Show
        when={available()}
        fallback={
          <void-stack gap="tight">
            <void-select size="sm">
              <select
                name="assignee"
                data-filter="assignee"
                aria-label="Assignee"
                value={special(props.value) ? props.value : ''}
                onChange={(e: Event) => props.onChange((e.target as HTMLSelectElement).value)}
              >
                <option value="" selected={props.value === ''}>Any assignee</option>
                <option value="me" selected={props.value === 'me'}>Me</option>
                <option value="unassigned" selected={props.value === 'unassigned'}>Unassigned</option>
              </select>
            </void-select>
            <Show when={props.directory}>
              <void-input
                size="sm"
                aria-label="Assignee username"
                placeholder="Assignee username"
                data-assignee-fallback=""
                value={special(props.value) ? '' : props.value}
                ref={listen('void-change', (e: Event) => props.onChange(eventValue(e).trim()))}
              ></void-input>
            </Show>
          </void-stack>
        }
      >
        <void-combobox
          size="sm"
          name="assignee"
          placeholder="Any assignee"
          data-filter="assignee"
          value={props.value}
          ref={listen('void-change', (e: Event) => {
            const v = eventValue(e).trim();
            props.onChange(v === ANYONE ? '' : v);
          })}
        >
          <void-combobox-content>
            <void-option value={ANYONE}>Any assignee</void-option>
            <void-option value="me">Me</void-option>
            <void-option value="unassigned">Unassigned</void-option>
            <Show when={custom()}>
              <void-option value={props.value}>{props.value}</void-option>
            </Show>
            <PrincipalOptions groups={groups()} />
          </void-combobox-content>
        </void-combobox>
      </Show>
    </void-field>
  );
}
