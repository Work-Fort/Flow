// SPDX-License-Identifier: Apache-2.0
// The Nexus servers that may receive Flow's credentials.
import { NexusCredential, NexusPurpose, type NexusBlockedUse } from '@workfort/proto';
import { createSignal, For, Show } from 'solid-js';
import { useBusy } from '../lib/busy';
import { eventValue, listen } from '../lib/events';
import { createNexusOriginsStore, type NexusOrigin, type OriginSaveState } from '../stores/nexus-origins';
import { lastChanged } from './runtime-settings';

const PURPOSES: [NexusPurpose, string][] = [
  [NexusPurpose.WORKERS, 'Workers'],
  [NexusPurpose.JOBS, 'Jobs'],
  [NexusPurpose.WEBHOOK_REPLAY, 'Replays'],
];

const CREDENTIALS: [NexusCredential, string][] = [
  [NexusCredential.NONE, 'None'],
  [NexusCredential.WORKER_KEY, 'Worker key'],
  [NexusCredential.JOBS_KEY, 'Jobs key'],
  [NexusCredential.SERVICE_TOKEN, 'Service token'],
  [NexusCredential.CLIENT_CERTIFICATE, 'Client certificate'],
];

const PROBLEMS: Partial<Record<OriginSaveState['kind'], string>> = {
  'read-only': 'Only admins can change trusted Compute servers.',
  stale: 'Approvals changed elsewhere. Reloaded the latest list.',
  invalid: 'Check the server URL, purpose, and credential and try again.',
  failed: 'Could not update trusted Compute servers.',
};

/** The name of a value; its number for one of a newer Flow. */
const nameOf = <T extends number>(names: [T, string][], value: T) => names.find(([v]) => v === value)?.[1] ?? String(value);

const originKey = (o: NexusOrigin) => `${o.url} ${o.purpose} ${o.credential}`;

const blockedText = (b: NexusBlockedUse) => {
  const missing = b.missingApprovals.map((c) => nameOf(CREDENTIALS, c)).join(', ');
  return `${b.url}: ${nameOf(PURPOSES, b.purpose)} (missing: ${missing}; ${b.blockedReferences} pinned)`;
};

function EnumSelect<T extends number>(props: { label: string; options: [T, string][]; value: T; onChange: (value: T) => void }) {
  return (
    <void-select>
      <select aria-label={props.label} onChange={(e: Event) => props.onChange(Number((e.target as HTMLSelectElement).value) as T)}>
        {props.options.map(([value, text]) => (
          <option value={String(value)} selected={props.value === value}>{text}</option>
        ))}
      </select>
    </void-select>
  );
}

/** The approved Nexus servers, for those who may see them; nothing for anyone else. */
export function TrustedNexusOriginsSection() {
  const { stored, forbidden, saveState, save, approve, revoke, clearResult, reload } = createNexusOriginsStore();
  const [url, setUrl] = createSignal('');
  const [purpose, setPurpose] = createSignal<NexusPurpose>(NexusPurpose.WORKERS);
  const [credential, setCredential] = createSignal<NexusCredential>(NexusCredential.NONE);
  const loaded = () => stored() !== undefined;
  const saving = () => saveState().kind === 'saving';
  const blocked = () => stored()?.blocked ?? [];
  const changedText = () => lastChanged(stored());

  useBusy(() => !forbidden() && (saving() || url().trim() !== ''));

  async function submit() {
    const typed = url();
    const { kind } = await approve({ url: typed.trim(), purpose: purpose(), credential: credential() });
    // What was typed while saving stays.
    if (kind === 'saved') setUrl((now) => (now === typed ? '' : now));
  }

  async function retry() {
    const s = saveState();
    if (s.kind !== 'failed') return;
    const { action, origin } = s.change;
    const { kind } = await save(s.change);
    if (kind === 'saved' && action === 'add') setUrl((now) => (now.trim() === origin.url ? '' : now));
  }

  return (
    // Nothing while loading either: the section must not flash up for those who may not see it.
    <Show when={!forbidden() && (loaded() || !!stored.error)}>
      <void-section data-section="nexus-origins">
        <void-section-head>
          <h2>Trusted Compute servers</h2>
        </void-section-head>
        <span data-void-type="caption">Approve which Compute servers may receive Workflows credentials.</span>
        <Show
          when={loaded()}
          fallback={
            <void-rows>
              <void-row>
                <void-row-text>
                  <span data-void-type="caption" role="alert">Could not load trusted Compute servers.</span>
                </void-row-text>
                <void-button size="sm" variant="outline" onClick={() => void reload()}>
                  Try again
                </void-button>
              </void-row>
            </void-rows>
          }
        >
          <Show when={blocked().length > 0}>
            <void-stack gap="tight" data-blocked>
              <h3>Blocked Compute servers</h3>
              <void-rows>
                <For each={blocked()} keyed={(b) => `${b.url} ${b.purpose}`}>
                  {(b) => (
                    <void-row>
                      <void-row-text>
                        <span>{blockedText(b())}</span>
                      </void-row-text>
                    </void-row>
                  )}
                </For>
              </void-rows>
            </void-stack>
          </Show>
          <void-rows data-approved>
            <Show when={stored()!.origins.length === 0}>
              <void-row>
                <void-row-text>
                  <span data-void-type="caption">No trusted Compute servers approved yet.</span>
                </void-row-text>
              </void-row>
            </Show>
            <For each={stored()!.origins} keyed={originKey}>
              {(o) => (
                <void-row data-origin>
                  <void-row-text>
                    <span>{o().url}</span>
                    <span data-void-type="caption">{nameOf(PURPOSES, o().purpose)}</span>
                    <span data-void-type="caption">{nameOf(CREDENTIALS, o().credential)}</span>
                  </void-row-text>
                  <void-button size="sm" variant="outline" disabled={saving()} onClick={() => void revoke(o())}>
                    Revoke
                  </void-button>
                </void-row>
              )}
            </For>
          </void-rows>
          <void-stack gap="tight" data-approve>
            <void-input
              size="sm"
              aria-label="Compute server URL"
              placeholder="https://compute.example.com"
              value={url()}
              ref={listen('void-input', (e: Event) => {
                setUrl(eventValue(e));
                clearResult();
              })}
            ></void-input>
            <EnumSelect
              label="Purpose"
              options={PURPOSES}
              value={purpose()}
              onChange={(v) => {
                setPurpose(v);
                clearResult();
              }}
            />
            <EnumSelect
              label="Credential"
              options={CREDENTIALS}
              value={credential()}
              onChange={(v) => {
                setCredential(v);
                clearResult();
              }}
            />
            <void-actions>
              <void-button size="sm" variant="outline" disabled={saving() || url().trim() === ''} onClick={() => void submit()}>
                Approve
              </void-button>
            </void-actions>
          </void-stack>
          <span data-void-type="caption" role="status">{saveState().kind === 'saved' ? 'Saved' : ''}</span>
          <Show when={PROBLEMS[saveState().kind]}>
            <void-alert color="warning" role="alert">
              <void-alert-description>{PROBLEMS[saveState().kind]}</void-alert-description>
            </void-alert>
          </Show>
          <Show when={saveState().kind === 'failed'}>
            <void-actions>
              <void-button size="sm" variant="outline" onClick={() => void retry()}>
                Try again
              </void-button>
            </void-actions>
          </Show>
          <Show when={changedText()}>
            <span data-void-type="caption" data-last-changed>{changedText()}</span>
          </Show>
        </Show>
      </void-section>
    </Show>
  );
}
