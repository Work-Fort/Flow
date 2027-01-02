// SPDX-License-Identifier: Apache-2.0
// `/flow/boards?setup=<template>`: starts a board from an imported workflow.
// The workflow says what it needs (its slots, in its author's words) and the
// person chooses who and what that is in this fort.
import { createMemo, createSignal, flush, For, onCleanup, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { useBusy } from '../lib/busy';
import { adoptStyles } from '../lib/adopt-styles';
import { FlowAPIError } from '../client';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { createResource } from '../lib/resource';
import {
  fillRules,
  fillTemplate,
  jobChoices,
  needsRepository,
  openSlots,
  personMayDecide,
  repoConfigs,
  usableRepos,
  type Binding,
  type Bindings,
} from '../lib/template-setup';
import { createInstance, fetchInstances } from '../stores/instances';
import { groupPrincipals, loadPrincipals, principalName, type Principal } from '../stores/principals';
import { ProvisioningFailure } from '../stores/provisioning';
import { createSetupChoices } from '../stores/setup-choices';
import { fetchTemplate, patchTemplate, type TemplateSlot } from '../stores/templates';
import { isPlainClick } from './primitives/item-link';
import { PrincipalAvatar } from './principal-avatar';

const CSS = `
/* As wide as void-rows gets. */
.flow-setup { max-inline-size: 42.5rem; gap: var(--void-space-6); }
.flow-setup-back { display: inline-flex; align-items: center; gap: var(--void-space-2); min-block-size: 2.75rem; margin-block: calc(-1 * var(--void-space-3)); color: var(--void-color-text-muted); text-decoration: none; }
.flow-setup-back:hover { color: var(--void-color-text); }
/* A picture, not a control: no hairline beside it. */
.flow-setup void-combobox-start { align-items: center; padding-inline-start: var(--void-space-3); border: 0; }
.flow-setup void-rows { border: 1px solid var(--void-color-border); border-radius: var(--void-radius-lg); --void-rows-rule-edge: 0; }
.flow-setup void-row { padding-inline: var(--void-space-4); }
.flow-setup void-row-text { flex: 1 1 14rem; min-inline-size: 0; overflow-wrap: anywhere; }
.flow-setup void-row-text > span:first-child { font-weight: var(--void-weight-medium); }
.flow-setup void-row > void-field { flex: 0 1 18rem; min-inline-size: 0; }
.flow-setup-end { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: var(--void-space-3); }
.flow-setup-end > void-actions { margin-inline-start: auto; }
.flow-setup-missing { color: var(--void-color-text-muted); }
@media (max-width: 47.99rem) {
  .flow-setup void-row { flex-flow: column nowrap; align-items: stretch; }
  .flow-setup void-row-text, .flow-setup void-row > void-field { flex: none; }
  .flow-setup-end > * { flex: 1 1 100%; }
  .flow-setup-end void-button { flex: 1 1 0; }
}
`;

const AGENT_ICON = 'M12 4v4M7 8h10a2 2 0 0 1 2 2v7a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2v-7a2 2 0 0 1 2-2M2 13v2M22 13v2M9 13v1M15 13v1';

/** Value of "No job" and the like: an option needs one of its own. */
const NONE = 'none';

interface Choice {
  value: string;
  label: string;
  /** Also found by this, such as a username. */
  detail?: string;
  binding?: Binding;
  person?: boolean;
}

interface ChoiceGroup {
  label?: string;
  choices: Choice[];
}

/** One line of the form. */
interface Row {
  id: string;
  label: string;
  description?: string;
  optional?: boolean;
  placeholder: string;
  groups: ChoiceGroup[];
  agent?: boolean;
}

interface Section {
  id: string;
  title?: string;
  rows: Row[];
}

const KINDS: Record<string, { placeholder: string; none: string }> = {
  role: { placeholder: 'Choose a person or group', none: '' },
  agent: { placeholder: 'Choose an agent', none: 'No agent' },
  channel: { placeholder: 'Choose a channel', none: 'No channel' },
  job: { placeholder: 'Choose a job', none: 'No job' },
};

const byLabel = (a: Choice, b: Choice) => a.label.localeCompare(b.label);
const slotRow = (key: string) => `slot-${key}`;
const reason = (e: unknown) => (e instanceof ProvisioningFailure ? e.message : errorText(e));
/** What a service said about a failure; empty when none answered. */
const serviceReason = (e: unknown) => (e instanceof ProvisioningFailure || e instanceof FlowAPIError ? reason(e) : '');

function principalChoice(p: Principal, binding: Binding): Choice {
  const name = principalName(p);
  const handle = p.username && name !== `@${p.username}` ? `@${p.username}` : undefined;
  return { value: `${binding.kind}:${p.principal}`, label: name, detail: handle, binding, person: binding.kind === 'person' };
}

interface Props {
  /** ID or key. */
  templateId: string;
  fort?: string;
  boardsHref: string;
  /** Leaves for the list of boards. */
  onLeave: () => void;
  onStarted: (instanceId: string) => void;
}

export function TemplateSetup(props: Props) {
  adoptStyles(CSS);
  const aborter = new AbortController();
  onCleanup(() => aborter.abort());
  const services = createSetupChoices(props.fort, aborter.signal);

  const [loaded, { refetch }] = createResource(async () => {
    const [template, teams, instances] = await Promise.all([fetchTemplate(props.templateId), services.teams(), fetchInstances()]);
    const hasBoards = instances.some((i) => i.template_id === template.id);
    const slots = openSlots(template, hasBoards);
    /** Asks a service only when a slot needs it. An optional choice doesn't hold up the others. */
    const ask = async <T,>(kind: string, list: () => Promise<T[]>): Promise<T[]> => {
      const needs = slots.filter((s) => s.kind === kind);
      if (needs.length === 0) return [];
      return needs.every((s) => s.optional) ? list().catch(() => []) : list();
    };
    const principals = loadPrincipals();
    const [roles, agents, channels, jobs, repos, directory] = await Promise.all([
      ask('role', services.roles),
      ask('agent', async () => {
        const d = await principals;
        if (!d.available) throw new ProvisioningFailure(0);
        return groupPrincipals(d.principals).agents;
      }),
      ask('channel', services.channels),
      ask('job', services.jobs),
      needsRepository(template) ? services.repos() : [],
      principals,
    ]);
    return { template, teams, hasBoards, slots, roles, agents, channels, jobs, repos, people: groupPrincipals(directory.principals).humans };
  });

  const [values, setValues] = createSignal<Record<string, string>>({});
  const [name, setName] = createSignal<string>();
  // After the first try, what is missing is marked where it is.
  const [tried, setTried] = createSignal(false);
  const [starting, setStarting] = createSignal(false);
  const [failure, setFailure] = createSignal<string | null>(null);
  useBusy(() => starting() || name() !== undefined || Object.keys(values()).length > 0);
  let root: HTMLElement | undefined;

  const boardName = () => name() ?? loaded()?.template.name ?? '';

  function slotChoices(slot: TemplateSlot): ChoiceGroup[] {
    const l = loaded()!;
    switch (slot.kind) {
      case 'role': {
        const groups = l.roles.map((r): Choice => ({ value: `role:${r.id}`, label: r.name, binding: { kind: 'role', id: r.id } })).sort(byLabel);
        const people = personMayDecide(l.template, slot.key) ? l.people.map((p) => principalChoice(p, { kind: 'person', principal: p.principal })) : [];
        return [
          { label: 'People', choices: people },
          { label: 'Groups', choices: groups },
        ];
      }
      case 'agent':
        return [{ choices: l.agents.map((a) => principalChoice(a, { kind: 'agent', principal: a.principal, handle: a.username || a.principal })) }];
      case 'channel':
        return [{ choices: l.channels.map((c): Choice => ({ value: c.name, label: `# ${c.name}`, binding: { kind: 'channel', name: c.name } })).sort(byLabel) }];
      case 'job':
        return [{ choices: jobChoices(l.template, l.jobs).map((j, i): Choice => ({ value: `job:${i}`, label: j.label, binding: { kind: 'job', document: j.document } })) }];
      default:
        return [];
    }
  }

  const sections = createMemo((): Section[] => {
    const l = loaded();
    if (!l) return [];
    const rows = (kind: string) =>
      l.slots
        .filter((s) => s.kind === kind)
        .map((s): Row => {
          const words = KINDS[kind]!;
          const groups = slotChoices(s);
          return {
            id: slotRow(s.key),
            label: s.label || s.key,
            description: s.description,
            optional: s.optional,
            placeholder: kind === 'role' && groups[0]!.choices.length === 0 ? 'Choose a group' : words.placeholder,
            groups: s.optional ? [{ choices: [{ value: NONE, label: words.none }] }, ...groups] : groups,
            agent: kind === 'agent',
          };
        });
    const repository: Row[] = needsRepository(l.template)
      ? [
          {
            id: 'repository',
            label: 'Repository',
            placeholder: 'Choose a repository',
            groups: [{ choices: usableRepos(l.template, l.repos).map((r): Choice => ({ value: r.name, label: r.name })).sort(byLabel) }],
          },
        ]
      : [];
    const team: Row = {
      id: 'team',
      label: 'Team',
      description: 'Who it belongs to',
      placeholder: 'Choose a team',
      groups: [{ choices: l.teams.map((t): Choice => ({ value: t.id, label: t.displayName || t.name || t.slug })).sort(byLabel) }],
    };
    return [
      { id: 'board', rows: [team] },
      { id: 'deciders', title: 'Who decides', rows: rows('role') },
      { id: 'agents', title: 'Agents', rows: rows('agent') },
      { id: 'connections', title: 'Connections', rows: [...rows('channel'), ...repository, ...rows('job')] },
    ].filter((s) => s.rows.length > 0);
  });

  const valueOf = (row: Row) => values()[row.id] ?? (row.optional ? NONE : '');
  const chosen = (row: Row) => row.groups.flatMap((g) => g.choices).find((c) => c.value === valueOf(row));

  const missingText = (label: string) => `${label} is still missing.`;
  const missing = createMemo((): { id: string; label: string; placeholder?: string }[] => [
    ...(boardName().trim() ? [] : [{ id: 'name', label: 'Name' }]),
    ...sections().flatMap((s) => s.rows).filter((r) => !chosen(r)),
  ]);
  const errorOf = (id: string) => {
    const m = tried() ? missing().find((x) => x.id === id) : undefined;
    return m && (m.placeholder ? `${m.placeholder}.` : missingText(m.label));
  };

  function choose(id: string, value: string) {
    setValues((v) => ({ ...v, [id]: value }));
    setFailure(null);
  }

  /** Brings a field into view with its label and error, and puts the focus in it. */
  function showField(id: string) {
    const row = root?.querySelector(`[data-row="${id}"]`);
    const control = row?.querySelector<HTMLElement & { open?: boolean }>(`[name="${id}"]`);
    // The components render a native field and cannot take focus themselves.
    (control?.querySelector('input') ?? control)?.focus({ preventScroll: true });
    // Focus opens the list of a combobox, which would cover the error.
    if (control?.open) control.open = false;
    row?.scrollIntoView?.({ block: 'center' });
  }

  /** A combobox opens as it gets the focus. One that has it already, as after `showField`, opens on a press too. */
  function openOnPress(e: Event) {
    const combobox = e.currentTarget as HTMLElement & { open?: boolean };
    if (!starting() && !combobox.open && (e.target as Element).matches('input')) combobox.open = true;
  }

  async function start() {
    const l = loaded();
    if (!l || starting()) return;
    setTried(true);
    flush();
    const first = missing()[0];
    if (first) {
      showField(first.id);
      return;
    }
    const rows = sections().flatMap((s) => s.rows);
    const bindings: Bindings = Object.fromEntries(
      l.slots.map((s) => [s.key, chosen(rows.find((r) => r.id === slotRow(s.key))!)?.binding])
    );
    const repo = l.repos.find((r) => r.name === values().repository);
    setStarting(true);
    setFailure(null);
    try {
      // From the template as it was read, so a second try can change a choice that the first one saved.
      const patch = fillTemplate(l.template, bindings);
      if (patch) await patchTemplate(l.template.id, patch);
      const rules = fillRules(l.template.starter_rules ?? [], bindings);
      const board = await createInstance({
        template_id: l.template.id,
        team_id: values().team!,
        name: boardName().trim(),
        ...(repo && { integration_configs: repoConfigs(repo) }),
        ...(rules.length > 0 && { rules }),
      });
      if (!aborter.signal.aborted) props.onStarted(board.id);
    } catch (e) {
      setFailure(serviceReason(e));
    } finally {
      setStarting(false);
    }
  }

  function leave(e: MouseEvent) {
    if (!isPlainClick(e)) return;
    e.preventDefault();
    props.onLeave();
  }

  const line = (id: string, label: string, description: string | undefined, control: () => JSX.Element) => (
    <void-row data-row={id}>
      <void-row-text>
        <span>{label}</span>
        <Show when={description}>
          <span data-void-type="caption">{description}</span>
        </Show>
      </void-row-text>
      <void-field error={errorOf(id)}>{control()}</void-field>
    </void-row>
  );

  const picker = (row: Row) =>
    line(row.id, row.label, row.description, () => (
      <void-combobox
        name={row.id}
        aria-label={row.label}
        placeholder={row.placeholder}
        show-arrow
        value={valueOf(row)}
        disabled={starting()}
        ref={[listen('void-change', (e: Event) => choose(row.id, eventValue(e))), listen('click', openOnPress)]}
      >
        <Show when={chosen(row)?.person || (row.agent && chosen(row)?.binding)}>
          <void-combobox-start>
            <Show
              when={chosen(row)?.person}
              fallback={
                <svg viewBox="0 0 24 24" width="1.25em" height="1.25em" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d={AGENT_ICON} />
                </svg>
              }
            >
              <PrincipalAvatar name={chosen(row)!.label} size="1.5rem" />
            </Show>
          </void-combobox-start>
        </Show>
        <void-combobox-content>
          <For each={row.groups.filter((g) => g.choices.length > 0)}>
            {(g) => (
              <Show when={g.label} fallback={<Options choices={g.choices} value={valueOf(row)} />}>
                <void-option-group>
                  <void-option-group-label>{g.label}</void-option-group-label>
                  <Options choices={g.choices} value={valueOf(row)} />
                </void-option-group>
              </Show>
            )}
          </For>
        </void-combobox-content>
      </void-combobox>
    ));

  return (
    <>
      <a class="flow-setup-back" href={props.boardsHref} data-action="back" onClick={leave}>
        <svg viewBox="0 0 24 24" width="1em" height="1em" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="m15 18-6-6 6-6" />
        </svg>
        Boards
      </a>
      <void-page-head flush>
        <Show when={loaded()}>
          {(l) => (
            <>
              <h1>Set up {l().template.name}</h1>
              <p>Choose who does what.{l().hasBoards ? '' : ' Nothing starts before you press Start.'}</p>
            </>
          )}
        </Show>
      </void-page-head>
      <Show
        when={loaded()}
        fallback={
          <Show
            when={loaded.error && !loaded.loading}
            fallback={
              <void-stack gap="tight">
                <void-skeleton shape="text" />
                <void-skeleton shape="text" />
                <void-skeleton shape="text" />
              </void-stack>
            }
          >
            <void-stack>
              <void-banner color="error" role="alert" data-error="options">
                <void-banner-title>Could not load setup options.</void-banner-title>
                <void-banner-description>{reason(loaded.error)}</void-banner-description>
              </void-banner>
              <void-actions>
                <void-button variant="outline" data-action="reload" onClick={() => void refetch()}>Try again</void-button>
              </void-actions>
            </void-stack>
          </Show>
        }
      >
        {(l) => (
          <void-stack class="flow-setup" ref={(el: HTMLElement) => { root = el; }}>
            <For each={sections()}>
              {(s) => (
                <void-section data-section={s.id}>
                  <Show when={s.title}>
                    <void-section-head><h2>{s.title}</h2></void-section-head>
                  </Show>
                  <void-rows>
                    <Show when={s.id === 'board'}>
                      {line('name', 'Name', 'What people see in Workflows', () => (
                        <void-input
                          name="name"
                          aria-label="Name"
                          value={boardName()}
                          disabled={starting()}
                          ref={listen('void-input', (e: Event) => { setName(eventValue(e)); setFailure(null); })}
                        ></void-input>
                      ))}
                    </Show>
                    <For each={s.rows}>{picker}</For>
                  </void-rows>
                </void-section>
              )}
            </For>
            <Show when={failure() !== null}>
              <void-banner color="error" role="alert" data-error="start">
                <void-banner-title>{boardName().trim()} could not be started. Try again.</void-banner-title>
                <Show when={failure()}>
                  <void-banner-description>{failure()}</void-banner-description>
                </Show>
              </void-banner>
            </Show>
            <div class="flow-setup-end">
              <span class="flow-setup-missing" data-void-type="body" role="status" data-missing="">{missing()[0] ? missingText(missing()[0]!.label) : ''}</span>
              <void-actions>
                <void-button variant="outline" data-action="not-now" disabled={starting()} onClick={() => props.onLeave()}>Not now</void-button>
                <void-button variant="filled" data-action="start" disabled={starting()} onClick={() => void start()}>
                  {l().hasBoards ? 'Try on a new board' : 'Start'}
                </void-button>
              </void-actions>
            </div>
          </void-stack>
        )}
      </Show>
    </>
  );
}

/** The chosen one has its name alone as its label, which is what the closed field shows. */
function Options(props: { choices: Choice[]; value: string }) {
  return (
    <For each={props.choices}>
      {(c) => (
        <void-option value={c.value} label={c.value === props.value ? c.label : undefined}>{c.detail ? `${c.label} (${c.detail})` : c.label}</void-option>
      )}
    </For>
  );
}
