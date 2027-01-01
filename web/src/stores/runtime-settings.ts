// SPDX-License-Identifier: Apache-2.0
// The settings of Flow that can be changed while it runs (GET and PATCH /v1/settings/runtime).
import { createSignal } from 'solid-js';
import {
  AutoSwitchMode,
  GetRuntimeSettingsResponseSchema,
  PatchRuntimeSettingsRequestSchema,
  fromWireJson,
  toWireJson,
  type GetRuntimeSettingsResponse,
} from '@workfort/proto';
import { flowAPI, FlowAPIError } from '../client';
import { createResource } from '../lib/resource';

type JsonValue = Parameters<typeof fromWireJson>[1];

const PATH = '/v1/settings/runtime';

export type SettingValue = 'off' | 'dry-run' | 'on';

/** A Nexus server that runs jobs only for some projects (prj_...) or workflows (ins_...). */
export interface ScopedJobsServer {
  url: string;
  scopes: string[];
}

/** The settings that are switches, by their wire names. */
export interface ToggleValues {
  auto_switch: SettingValue;
  wake_controller: SettingValue;
  advertise_notification_path: SettingValue;
}

/** The worker defaults and Nexus connections, by their wire names. An empty value clears one. */
export interface NexusValues {
  nexus_vm_image: string;
  nexus_network: string;
  nexus_worker_shares: string[];
  nexus_urls: string[];
  default_nexus_jobs_url: string;
  scoped_nexus_jobs_urls: ScopedJobsServer[];
  nexus_webhook_subscriptions: string[];
}

/** How long a run of a worker may take, in seconds; 0 is unlimited. */
export interface LimitValues {
  worker_timeout_seconds: number;
}

export type SettingValues = ToggleValues & LimitValues & NexusValues;
export type ToggleSetting = keyof ToggleValues;
export type NexusSetting = keyof NexusValues;
/** The settings by their wire names, which `apply_error` uses too. */
export type RuntimeSetting = keyof SettingValues;

const MODES: Record<SettingValue, string> = {
  off: 'AUTO_SWITCH_MODE_OFF',
  'dry-run': 'AUTO_SWITCH_MODE_DRY_RUN',
  on: 'AUTO_SWITCH_MODE_ON',
};

/** Each setting as a change of it is sent. A list is in a message of its own, so that an empty one clears it. */
const TO_WIRE: { [K in RuntimeSetting]: (value: SettingValues[K]) => JsonValue } = {
  auto_switch: (v) => MODES[v],
  wake_controller: (v) => v === 'on',
  advertise_notification_path: (v) => v === 'on',
  worker_timeout_seconds: (v) => v,
  nexus_vm_image: (v) => v,
  nexus_network: (v) => v,
  nexus_worker_shares: (shares) => ({ shares }),
  nexus_urls: (urls) => ({ urls }),
  default_nexus_jobs_url: (v) => v,
  scoped_nexus_jobs_urls: (servers) => ({ destinations: servers.map(({ url, scopes }) => ({ url, scopes })) }),
  nexus_webhook_subscriptions: (ids) => ({ subscriptions: ids.map((subscription_id) => ({ subscription_id })) }),
};

function decode(raw: JsonValue): GetRuntimeSettingsResponse {
  const res = fromWireJson(GetRuntimeSettingsResponseSchema, raw);
  if (!res.settings) throw new Error('runtime settings: the answer has no settings');
  return res;
}

export const runtimeSettingsAPI = {
  get: async (): Promise<GetRuntimeSettingsResponse> => decode(await flowAPI.get<JsonValue>(PATH)),
  /** Changes one setting; Flow refuses it (409) if `revision` is not the saved one any more. */
  set: async <K extends RuntimeSetting>(setting: K, value: SettingValues[K], revision: bigint): Promise<GetRuntimeSettingsResponse> => {
    const req = fromWireJson(PatchRuntimeSettingsRequestSchema, {
      expected_revision: revision.toString(),
      [setting]: TO_WIRE[setting](value),
    });
    return decode(await flowAPI.patch<JsonValue>(PATH, toWireJson(PatchRuntimeSettingsRequestSchema, req)));
  },
};

/** The saved value of a switch; undefined for a mode that this UI doesn't know. */
export function savedValue(res: GetRuntimeSettingsResponse, setting: ToggleSetting): SettingValue | undefined {
  const s = res.settings!;
  switch (setting) {
    case 'auto_switch':
      switch (s.autoSwitch) {
        case AutoSwitchMode.OFF: return 'off';
        case AutoSwitchMode.DRY_RUN: return 'dry-run';
        case AutoSwitchMode.ON: return 'on';
        default: return undefined;
      }
    case 'wake_controller':
      return s.wakeController ? 'on' : 'off';
    case 'advertise_notification_path':
      return s.advertiseNotificationPath ? 'on' : 'off';
  }
}

/** The saved worker timeout in seconds, 0 for unlimited; undefined if Flow is older than the setting. */
export const savedWorkerTimeout = (res: GetRuntimeSettingsResponse): number | undefined => res.settings!.workerTimeoutSeconds;

/** The saved worker defaults and Nexus connections. */
export function savedNexusValues(res: GetRuntimeSettingsResponse): NexusValues {
  const s = res.settings!;
  return {
    nexus_vm_image: s.nexusVmImage,
    nexus_network: s.nexusNetwork,
    nexus_worker_shares: s.nexusWorkerShares,
    nexus_urls: s.nexusUrls,
    default_nexus_jobs_url: s.defaultNexusJobsUrl,
    scoped_nexus_jobs_urls: s.scopedNexusJobsUrls.map(({ url, scopes }) => ({ url, scopes })),
    nexus_webhook_subscriptions: s.nexusWebhookSubscriptions.map((w) => w.subscriptionId),
  };
}

/** Why saved settings are not in effect: per setting, or `all` if Flow doesn't say which. */
export type ApplyNotices = Partial<Record<RuntimeSetting | 'all', string>>;

// "<setting>: <why>", or "<setting> has a server that is not approved ...".
const NAMED_REASON = new RegExp(`(?:^|; )(${Object.keys(TO_WIRE).join('|')})(?:: | (?=has ))`);

/**
 * Flow has one `apply_error` for all settings: the reasons, each with its
 * setting, joined by "; ". Settings it doesn't name are in effect.
 */
export function applyNotices(res: GetRuntimeSettingsResponse): ApplyNotices {
  if (res.appliedRevision === res.savedRevision && !res.applyError) return {};
  if (!res.applyError || /^revision \d+ is being applied$/.test(res.applyError)) {
    return { all: 'Saved, waiting to take effect.' };
  }
  const [rest, ...named] = res.applyError.split(NAMED_REASON);
  if (rest) return { all: `Saved, not active: ${res.applyError}` };
  const out: ApplyNotices = {};
  for (let i = 0; i < named.length; i += 2) {
    const setting = named[i] as RuntimeSetting;
    // A setting can have several reasons, such as one for each webhook subscription.
    out[setting] = out[setting] ? `${out[setting]}; ${named[i + 1]}` : `Saved, not active: ${named[i + 1]}`;
  }
  return out;
}

/** Why Flow did not take a change. */
export type SaveProblem = 'stale' | 'untrusted-origin' | 'in-use' | 'invalid' | 'busy' | 'other';

export type SettingSaveState<V = SettingValues[RuntimeSetting]> =
  | { kind: 'idle' }
  | { kind: 'saving'; value: V }
  | { kind: 'saved' }
  /** The caller may read the settings, but not change them. */
  | { kind: 'read-only' }
  /** `value` is the choice that Flow did not take. */
  | { kind: 'failed'; value: V; problem: SaveProblem };

const IDLE: SettingSaveState<never> = { kind: 'idle' };
const hasStatus = (err: unknown, status: number) => err instanceof FlowAPIError && err.status === status;

/** The `code` of Flow's problem document; undefined if the answer isn't one. */
function errorCode(err: FlowAPIError): string | undefined {
  try {
    const code = (JSON.parse(err.message) as { code?: unknown } | null)?.code;
    return typeof code === 'string' ? code : undefined;
  } catch {
    return undefined;
  }
}

function saveProblem(err: unknown): SaveProblem | 'read-only' {
  if (!(err instanceof FlowAPIError)) return 'other';
  switch (errorCode(err)) {
    case 'permission_denied': return 'read-only';
    case 'stale_revision': return 'stale';
    case 'untrusted_origin': return 'untrusted-origin';
    case 'in_use': return 'in-use';
    case 'invalid_request': return 'invalid';
    case 'unavailable': return 'busy';
  }
  // Without a code that is known, such as from a proxy.
  switch (err.status) {
    case 403: return 'read-only';
    case 409: return 'stale';
    case 503: return 'busy';
    default: return 'other';
  }
}

interface QueuedSave {
  value: SettingValues[RuntimeSetting];
  done: (result: SettingSaveState) => void;
}

/** The saved runtime settings and their saver. */
export function createRuntimeSettingsStore() {
  const [stored, { mutate, refetch }] = createResource<GetRuntimeSettingsResponse>(runtimeSettingsAPI.get);
  const [states, setStates] = createSignal<Partial<Record<RuntimeSetting, SettingSaveState>>>({});
  const setState = (setting: RuntimeSetting, state: SettingSaveState) => setStates((prev) => ({ ...prev, [setting]: state }));

  // One save at a time, over all settings: each needs the revision that the one before it made.
  const queued = new Map<RuntimeSetting, QueuedSave>();
  let revision = 0n;
  let saving = false;

  async function saveOne(setting: RuntimeSetting, value: SettingValues[RuntimeSetting]): Promise<SettingSaveState> {
    try {
      const now = await runtimeSettingsAPI.set(setting, value, revision);
      revision = now.savedRevision;
      mutate(() => now);
      return { kind: 'saved' };
    } catch (err) {
      const problem = saveProblem(err);
      if (problem === 'read-only') return { kind: 'read-only' };
      if (problem !== 'stale') return { kind: 'failed', value, problem };
      // Someone else changed the settings: show theirs, so that another try is made on top of them.
      const latest = await refetch();
      if (!latest) return { kind: 'failed', value, problem: 'other' };
      revision = latest.savedRevision;
      return { kind: 'failed', value, problem };
    }
  }

  async function drain(from: bigint): Promise<void> {
    saving = true;
    revision = from;
    for (let next = queued.entries().next(); !next.done; next = queued.entries().next()) {
      const [name, { value, done }] = next.value;
      queued.delete(name);
      const result = await saveOne(name, value);
      if (!queued.has(name)) setState(name, result);
      done(result);
    }
    saving = false;
  }

  /** Saves one setting, after those that wait already. Returns how it went; `idle` if a later choice replaced this one. */
  function save<K extends RuntimeSetting>(setting: K, value: SettingValues[K]): Promise<SettingSaveState> {
    const current = stored();
    if (!current) return Promise.resolve(IDLE);
    return new Promise((done) => {
      queued.get(setting)?.done(IDLE);
      queued.set(setting, { value, done });
      setState(setting, { kind: 'saving', value });
      if (!saving) void drain(current.savedRevision);
    });
  }

  const saveState = <K extends RuntimeSetting>(setting: K) => (states()[setting] ?? IDLE) as SettingSaveState<SettingValues[K]>;

  /** Forgets how the last save of a setting went. One that still runs goes on. */
  const clearResult = (setting: RuntimeSetting) => {
    if (saveState(setting).kind !== 'saving') setState(setting, IDLE);
  };

  /** The choice of a switch on screen: the one being saved, else the saved one. */
  const shown = (setting: ToggleSetting): SettingValue | undefined => {
    const s = saveState(setting);
    if (s.kind === 'saving') return s.value;
    const res = stored();
    return res && savedValue(res, setting);
  };

  /** The worker timeout on screen, like `shown`. */
  const shownWorkerTimeout = (): number | undefined => {
    const s = saveState('worker_timeout_seconds');
    if (s.kind === 'saving') return s.value;
    const res = stored();
    return res && savedWorkerTimeout(res);
  };

  /** The caller may not see the settings. */
  const forbidden = () => hasStatus(stored.error, 403);

  return { stored, forbidden, shown, shownWorkerTimeout, saveState, save, clearResult, reload: refetch };
}

export type RuntimeSettingsStore = ReturnType<typeof createRuntimeSettingsStore>;
