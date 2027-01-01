// SPDX-License-Identifier: Apache-2.0
// The worker defaults and Nexus connections among Flow's runtime settings.
import type { JSX } from '@solidjs/web';
import { createMemo, createSignal, For, Show } from 'solid-js';
import { useBusy } from '../lib/busy';
import { eventValue, listen } from '../lib/events';
import {
  applyNotices,
  savedNexusValues,
  type NexusSetting,
  type NexusValues,
  type RuntimeSettingsStore,
  type SaveProblem,
  type ScopedJobsServer,
  type SettingValues,
} from '../stores/runtime-settings';

const PROBLEMS: Record<SaveProblem, string> = {
  stale: 'Settings changed elsewhere. Reloaded the latest values.',
  'untrusted-origin': 'This Compute server must be approved under Trusted Compute servers first.',
  'in-use': 'Cannot remove a server or subscription that is still used by active work or workflows.',
  invalid: 'Check the format of this value and try again.',
  busy: 'Workflows is busy starting work. Try again shortly.',
  other: 'Could not save this setting.',
};

/** Problems that the same value may not have on another try. */
const RETRYABLE: SaveProblem[] = ['stale', 'busy', 'other'];

const URL_PLACEHOLDER = 'https://compute.example.com';

type SettingOf<V> = { [K in NexusSetting]: NexusValues[K] extends V ? K : never }[NexusSetting];

interface FieldText {
  label: string;
  caption: string;
  placeholder: string;
}

const LINE_FIELDS: Record<SettingOf<string>, FieldText> = {
  nexus_vm_image: {
    label: 'Worker VM image',
    caption: 'Default container or VM image for new Workflows workers.',
    placeholder: 'Leave blank to clear',
  },
  nexus_network: {
    label: 'Worker network',
    caption: 'Default Compute network name for worker VMs.',
    placeholder: 'Leave blank to clear',
  },
  default_nexus_jobs_url: {
    label: 'Default Compute jobs server',
    caption: 'Compute server URL that runs jobs for any project.',
    placeholder: URL_PLACEHOLDER,
  },
};

const LIST_FIELDS: Record<SettingOf<string[]>, FieldText> = {
  nexus_worker_shares: {
    label: 'Worker shares',
    caption: 'Default Compute share names mounted into worker VMs, one per line.',
    placeholder: 'One share name per line',
  },
  nexus_urls: {
    label: 'Worker Compute servers',
    caption: 'Compute server URLs where Workflows can start worker VMs, one per line.',
    placeholder: URL_PLACEHOLDER,
  },
  nexus_webhook_subscriptions: {
    label: 'Compute webhook subscriptions',
    caption: 'Webhook subscription IDs (wh_...) accepted from Compute, one per line.',
    placeholder: 'wh_...',
  },
};

const words = (text: string, separator: RegExp) => text.split(separator).map((w) => w.trim()).filter(Boolean);

/** A scoped jobs server as it is edited; `id` keeps its inputs in place when others go. */
interface ServerDraft {
  id: string;
  url: string;
  scopes: string;
}

const toDrafts = (servers: ScopedJobsServer[]): ServerDraft[] =>
  servers.map(({ url, scopes }, i) => ({ id: `saved-${i}`, url, scopes: scopes.join(', ') }));

/** Rows that were left blank are not sent. */
const fromDrafts = (drafts: ServerDraft[]): ScopedJobsServer[] =>
  drafts.map((d) => ({ url: d.url.trim(), scopes: words(d.scopes, /[\s,]+/) })).filter((s) => s.url || s.scopes.length > 0);

/** One setting that is edited as a `D` and saved on demand. */
function createField<K extends NexusSetting, D>(
  store: RuntimeSettingsStore,
  key: K,
  toDraft: (saved: NexusValues[K]) => D,
  fromDraft: (draft: D) => NexusValues[K] & SettingValues[K],
) {
  const [edited, setEdited] = createSignal<{ draft: D } | undefined>(undefined);
  const saved = createMemo(() => savedNexusValues(store.stored()!)[key]);
  const draft = createMemo(() => edited()?.draft ?? toDraft(saved()));
  const state = () => store.saveState(key);
  const saving = () => state().kind === 'saving';
  const changed = () => JSON.stringify(fromDraft(draft())) !== JSON.stringify(saved());

  function edit(next: D) {
    setEdited({ draft: next });
    store.clearResult(key);
  }

  function reset() {
    setEdited(undefined);
    store.clearResult(key);
  }

  async function save() {
    const sent = edited();
    if (!sent) return;
    const { kind } = await store.save(key, fromDraft(sent.draft));
    // What was typed while saving stays, unless the caller can't save at all.
    if (kind === 'read-only') setEdited(undefined);
    else if (kind === 'saved') setEdited((now) => (now === sent ? undefined : now));
  }

  const status = () => {
    const notices = applyNotices(store.stored()!);
    return notices[key] ?? (state().kind === 'saved' ? (notices.all ?? 'Saved') : '');
  };

  const problem = () => {
    const s = state();
    return s.kind === 'failed' ? s.problem : undefined;
  };

  return { key, draft, edit, reset, save, saving, changed, edited: () => edited() !== undefined, status, state, problem };
}

type FieldState = Omit<ReturnType<typeof createField>, 'draft' | 'edit'>;

/** The row of a setting: its text, how saving it went, its control and its buttons. */
function FieldRow(props: { field: FieldState; label: string; caption: string; actions?: JSX.Element; children: JSX.Element }) {
  const field = props.field;
  useBusy(() => field.changed() || field.saving());
  const retryable = () => {
    const p = field.problem();
    return p !== undefined && RETRYABLE.includes(p);
  };
  return (
    <void-row data-setting={field.key}>
      <void-row-text>
        <span>{props.label}</span>
        <span data-void-type="caption">{props.caption}</span>
        <span data-void-type="caption" role="status">{field.status()}</span>
        <Show when={field.state().kind === 'read-only'}>
          <span data-void-type="caption" role="alert">You have view-only access to runtime settings.</span>
        </Show>
        <Show when={field.problem()}>
          {(p) => <span data-void-type="caption" role="alert">{PROBLEMS[p()]}</span>}
        </Show>
      </void-row-text>
      <void-stack gap="tight">
        {props.children}
        <void-actions>
          {props.actions}
          <void-button size="sm" variant="outline" disabled={!field.edited() || field.saving()} onClick={() => field.reset()}>
            Reset
          </void-button>
          <void-button size="sm" variant="outline" disabled={!field.changed() || field.saving()} onClick={() => void field.save()}>
            {retryable() ? 'Try again' : 'Save'}
          </void-button>
        </void-actions>
      </void-stack>
    </void-row>
  );
}

function LineField(props: { store: RuntimeSettingsStore; name: SettingOf<string> }) {
  const { label, caption, placeholder } = LINE_FIELDS[props.name];
  const field = createField(props.store, props.name, (saved) => saved, (text: string) => text.trim());
  return (
    <FieldRow field={field} label={label} caption={caption}>
      <void-input
        size="sm"
        aria-label={label}
        placeholder={placeholder}
        value={field.draft()}
        ref={listen('void-input', (e: Event) => field.edit(eventValue(e)))}
      ></void-input>
    </FieldRow>
  );
}

function ListField(props: { store: RuntimeSettingsStore; name: SettingOf<string[]> }) {
  const { label, caption, placeholder } = LIST_FIELDS[props.name];
  const field = createField(props.store, props.name, (saved) => saved.join('\n'), (text: string) => words(text, /\n/));
  return (
    <FieldRow field={field} label={label} caption={caption}>
      <void-textarea
        size="sm"
        rows={2}
        max-rows={8}
        autosize
        aria-label={label}
        placeholder={placeholder}
        value={field.draft()}
        ref={listen('void-input', (e: Event) => field.edit(eventValue(e)))}
      ></void-textarea>
    </FieldRow>
  );
}

function ScopedServersField(props: { store: RuntimeSettingsStore }) {
  const field = createField(props.store, 'scoped_nexus_jobs_urls', toDrafts, fromDrafts);
  let added = 0;
  const change = (id: string, part: Partial<ServerDraft>) =>
    field.edit(field.draft().map((d) => (d.id === id ? { ...d, ...part } : d)));
  return (
    <FieldRow
      field={field}
      label="Scoped Compute jobs servers"
      caption="Compute job servers restricted to specific projects or workflows."
      actions={
        <void-button
          size="sm"
          variant="outline"
          onClick={() => field.edit([...field.draft(), { id: `added-${added++}`, url: '', scopes: '' }])}
        >
          Add server
        </void-button>
      }
    >
      <Show when={field.draft().length === 0}>
        <span data-void-type="caption">No scoped job servers configured.</span>
      </Show>
      <For each={field.draft()} keyed={(d) => d.id}>
        {(server) => (
          <void-stack gap="tight" data-server>
            <void-input
              size="sm"
              aria-label="Server URL"
              placeholder={URL_PLACEHOLDER}
              value={server().url}
              ref={listen('void-input', (e: Event) => change(server().id, { url: eventValue(e) }))}
            ></void-input>
            <void-input
              size="sm"
              aria-label="Project or workflow IDs"
              placeholder="prj_..., ins_..."
              value={server().scopes}
              ref={listen('void-input', (e: Event) => change(server().id, { scopes: eventValue(e) }))}
            ></void-input>
            <void-actions>
              <void-button
                size="sm"
                variant="outline"
                onClick={() => field.edit(field.draft().filter((d) => d.id !== server().id))}
              >
                Remove
              </void-button>
            </void-actions>
          </void-stack>
        )}
      </For>
    </FieldRow>
  );
}

/** Shown once the settings are loaded, so only to those who may see them. */
export function NexusSettingsSection(props: { store: RuntimeSettingsStore }) {
  const store = props.store;
  return (
    <void-section data-section="worker-defaults">
      <void-section-head>
        <h2>Worker defaults and Compute connections</h2>
      </void-section-head>
      <void-rows>
        <LineField store={store} name="nexus_vm_image" />
        <LineField store={store} name="nexus_network" />
        <ListField store={store} name="nexus_worker_shares" />
        <ListField store={store} name="nexus_urls" />
        <LineField store={store} name="default_nexus_jobs_url" />
        <ScopedServersField store={store} />
        <ListField store={store} name="nexus_webhook_subscriptions" />
      </void-rows>
    </void-section>
  );
}
