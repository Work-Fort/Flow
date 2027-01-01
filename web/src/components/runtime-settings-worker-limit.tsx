// SPDX-License-Identifier: Apache-2.0
// How long a run of a worker may take, the first of Flow's runtime settings.
import { createEffect, createSignal, Show } from 'solid-js';
import { useBusy } from '../lib/busy';
import { formatDuration } from '../lib/duration';
import { eventValue, listen } from '../lib/events';
import { applyNotices, type RuntimeSettingsStore } from '../stores/runtime-settings';

const KEY = 'worker_timeout_seconds';
const LABEL = 'Worker run limit';
const CUSTOM = 'custom';
const HOUR = 3600;
/** In the order of the dropdown; 0 is unlimited. */
const CHOICES = [HOUR, 2 * HOUR, 4 * HOUR, 8 * HOUR, 0];
const MAX_SECONDS = 2 ** 32 - 1;

const UNIT_SECONDS = { minutes: 60, hours: HOUR };
type Unit = keyof typeof UNIT_SECONDS;

/** Flow has 0 for unlimited, which is never shown. */
const limitText = (seconds: number) => (seconds === 0 ? 'Unlimited' : formatDuration(seconds));

interface Draft {
  amount: string;
  unit: Unit;
}

/** The saved limit as a start for another one. */
function toDraft(seconds: number | undefined): Draft {
  if (!seconds || seconds % 60) return { amount: '', unit: 'hours' };
  return seconds % HOUR ? { amount: String(seconds / 60), unit: 'minutes' } : { amount: String(seconds / HOUR), unit: 'hours' };
}

/** The seconds of a draft; undefined if it is not a limit, such as 0. */
function fromDraft({ amount, unit }: Draft): number | undefined {
  const text = amount.trim();
  const seconds = /^\d+(\.\d+)?$/.test(text) ? Math.round(Number(text) * UNIT_SECONDS[unit]) : 0;
  return seconds > 0 && seconds <= MAX_SECONDS ? seconds : undefined;
}

export function WorkerLimitRow(props: { store: RuntimeSettingsStore }) {
  const { stored, shownWorkerTimeout: shown, saveState, save, clearResult } = props.store;
  const [draft, setDraft] = createSignal<Draft | undefined>(undefined);
  const state = () => saveState(KEY);
  const kind = () => state().kind;
  const notices = () => applyNotices(stored()!);
  const entered = () => {
    const d = draft();
    return d && fromDraft(d);
  };
  /** A limit that isn't one of the choices gets one of its own. */
  const other = () => {
    const seconds = shown();
    return seconds === undefined || CHOICES.includes(seconds) ? undefined : seconds;
  };
  const choice = () => (draft() ? CUSTOM : String(shown() ?? ''));
  let select!: HTMLSelectElement;
  // Set after the options: a browser picks another one itself whenever they come or go.
  createEffect(
    () => [choice(), other()] as const,
    ([value]) => {
      select.value = value;
    },
  );
  useBusy(() => draft() !== undefined || kind() === 'saving');

  function choose(value: string) {
    if (value === CUSTOM) {
      clearResult(KEY);
      setDraft(toDraft(shown()));
      return;
    }
    setDraft(undefined);
    // Back from "Custom" to the limit that is saved: nothing to save.
    if (Number(value) !== shown()) void save(KEY, Number(value));
  }

  async function saveDraft() {
    const sent = draft();
    const seconds = entered();
    if (!sent || seconds === undefined) return;
    const result = await save(KEY, seconds);
    // What was typed while saving stays, unless the caller can't save at all.
    if (result.kind === 'read-only') setDraft(undefined);
    else if (result.kind === 'saved') setDraft((now) => (now === sent ? undefined : now));
  }

  function retry() {
    const s = state();
    if (s.kind === 'failed') void save(KEY, s.value);
  }

  return (
    <void-row data-setting={KEY}>
      <void-row-text>
        <span>{LABEL}</span>
        <span data-void-type="caption">
          Workers that reach this limit wrap up and are stopped. Changes apply only to newly started workers.
        </span>
        <span data-void-type="caption" role="status">
          {notices()[KEY] ?? (kind() === 'saved' && !notices().all ? 'Saved' : '')}
        </span>
        <Show when={kind() === 'read-only'}>
          <span data-void-type="caption" role="alert">You have view-only access to runtime settings.</span>
        </Show>
        <Show when={kind() === 'failed'}>
          <span data-void-type="caption" role="alert">Could not save this setting.</span>
        </Show>
        <Show when={draft()}>
          {(d) => (
            <div data-custom-limit style={{ display: 'flex', 'align-items': 'center', gap: 'var(--void-gap-tight)', 'margin-block-start': 'var(--void-gap-tight)' }}>
              {/* Not type="number": its arrows would cover the digits on a narrow screen. */}
              <void-input
                inputmode="decimal"
                aria-label="Custom limit"
                style={{ flex: '0 1 6rem', 'min-width': '0' }}
                value={d().amount}
                ref={listen('void-input', (e: Event) => setDraft({ ...d(), amount: eventValue(e) }))}
              ></void-input>
              {/* On a phone the number gives way, not the name of the unit. */}
              <void-select style={{ flex: 'none' }}>
                <select aria-label="Unit" onChange={(e: Event) => setDraft({ ...d(), unit: (e.target as HTMLSelectElement).value as Unit })}>
                  <option value="minutes" selected={d().unit === 'minutes'}>minutes</option>
                  <option value="hours" selected={d().unit === 'hours'}>hours</option>
                </select>
              </void-select>
              <void-button variant="outline" disabled={entered() === undefined || kind() === 'saving'} onClick={() => void saveDraft()}>
                Save
              </void-button>
            </div>
          )}
        </Show>
      </void-row-text>
      <Show when={kind() === 'failed' && !draft()}>
        <void-button size="sm" variant="outline" onClick={retry}>
          Try again
        </void-button>
      </Show>
      <void-select>
        <select ref={select} aria-label={LABEL} onChange={(e: Event) => choose((e.target as HTMLSelectElement).value)}>
          {/* An older Flow doesn't say: never shown as one of the limits. */}
          <Show when={shown() === undefined && !draft()}>
            <option value="" disabled>Not available</option>
          </Show>
          {CHOICES.map((seconds) => (
            <option value={String(seconds)}>{limitText(seconds)}</option>
          ))}
          <Show when={other()}>
            {(seconds) => <option value={String(seconds())}>{limitText(seconds())}</option>}
          </Show>
          <option value={CUSTOM}>Custom</option>
        </select>
      </void-select>
    </void-row>
  );
}
