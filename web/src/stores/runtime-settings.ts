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

/** The settings by their wire names, which `apply_error` uses too. */
export type RuntimeSetting = 'auto_switch' | 'wake_controller' | 'advertise_notification_path';
export type SettingValue = 'off' | 'dry-run' | 'on';

const MODES: Record<SettingValue, string> = {
  off: 'AUTO_SWITCH_MODE_OFF',
  'dry-run': 'AUTO_SWITCH_MODE_DRY_RUN',
  on: 'AUTO_SWITCH_MODE_ON',
};

function decode(raw: JsonValue): GetRuntimeSettingsResponse {
  const res = fromWireJson(GetRuntimeSettingsResponseSchema, raw);
  if (!res.settings) throw new Error('runtime settings: the answer has no settings');
  return res;
}

export const runtimeSettingsAPI = {
  get: async (): Promise<GetRuntimeSettingsResponse> => decode(await flowAPI.get<JsonValue>(PATH)),
  /** Changes one setting; Flow refuses it (409) if `revision` is not the saved one any more. */
  set: async (setting: RuntimeSetting, value: SettingValue, revision: bigint): Promise<GetRuntimeSettingsResponse> => {
    const req = fromWireJson(PatchRuntimeSettingsRequestSchema, {
      expected_revision: revision.toString(),
      [setting]: setting === 'auto_switch' ? MODES[value] : value === 'on',
    });
    return decode(await flowAPI.patch<JsonValue>(PATH, toWireJson(PatchRuntimeSettingsRequestSchema, req)));
  },
};

/** The saved value of a setting; undefined for a mode that this UI doesn't know. */
export function savedValue(res: GetRuntimeSettingsResponse, setting: RuntimeSetting): SettingValue | undefined {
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

/** Why saved settings are not in effect: per setting, or `all` if Flow doesn't say which. */
export type ApplyNotices = Partial<Record<RuntimeSetting | 'all', string>>;

/**
 * Flow has one `apply_error` for all settings: "<setting>: <why>", joined by
 * "; ". Settings it doesn't name are in effect.
 */
export function applyNotices(res: GetRuntimeSettingsResponse): ApplyNotices {
  if (res.appliedRevision === res.savedRevision && !res.applyError) return {};
  if (!res.applyError || /^revision \d+ is being applied$/.test(res.applyError)) {
    return { all: 'Saved, waiting to take effect.' };
  }
  const [rest, ...named] = res.applyError.split(/(?:^|; )(auto_switch|wake_controller|advertise_notification_path): /);
  if (rest) return { all: `Saved, not active: ${res.applyError}` };
  const out: ApplyNotices = {};
  for (let i = 0; i < named.length; i += 2) out[named[i] as RuntimeSetting] = `Saved, not active: ${named[i + 1]}`;
  return out;
}

export type SettingSaveState =
  | { kind: 'idle' }
  | { kind: 'saving'; value: SettingValue }
  | { kind: 'saved' }
  /** The caller may read the settings, but not change them. */
  | { kind: 'read-only' }
  /** `value` is the choice that Flow did not take. */
  | { kind: 'failed'; value: SettingValue };

const IDLE: SettingSaveState = { kind: 'idle' };
const hasStatus = (err: unknown, status: number) => err instanceof FlowAPIError && err.status === status;

/** The saved runtime settings and their saver. */
export function createRuntimeSettingsStore() {
  const [stored, { mutate, refetch }] = createResource<GetRuntimeSettingsResponse>(runtimeSettingsAPI.get);
  const [states, setStates] = createSignal<Partial<Record<RuntimeSetting, SettingSaveState>>>({});
  const setState = (setting: RuntimeSetting, state: SettingSaveState) => setStates((prev) => ({ ...prev, [setting]: state }));

  // One save at a time, over all settings: each needs the revision that the one before it made.
  const queued = new Map<RuntimeSetting, SettingValue>();
  let revision = 0n;
  let saving = false;

  async function saveOne(setting: RuntimeSetting, value: SettingValue): Promise<SettingSaveState> {
    try {
      const now = await runtimeSettingsAPI.set(setting, value, revision);
      revision = now.savedRevision;
      mutate(() => now);
      return { kind: 'saved' };
    } catch (err) {
      if (hasStatus(err, 403)) return { kind: 'read-only' };
      // Someone else changed the settings: show theirs, so that another try is made on top of them.
      if (hasStatus(err, 409)) revision = (await refetch())?.savedRevision ?? revision;
      return { kind: 'failed', value };
    }
  }

  async function save(setting: RuntimeSetting, value: SettingValue): Promise<void> {
    const current = stored();
    if (!current) return;
    queued.set(setting, value);
    setState(setting, { kind: 'saving', value });
    if (saving) return;
    saving = true;
    revision = current.savedRevision;
    for (let next = queued.entries().next(); !next.done; next = queued.entries().next()) {
      const [name, choice] = next.value;
      queued.delete(name);
      const result = await saveOne(name, choice);
      if (!queued.has(name)) setState(name, result);
    }
    saving = false;
  }

  const saveState = (setting: RuntimeSetting): SettingSaveState => states()[setting] ?? IDLE;

  /** The choice on screen: the one being saved, else the saved one. */
  const shown = (setting: RuntimeSetting): SettingValue | undefined => {
    const s = saveState(setting);
    if (s.kind === 'saving') return s.value;
    const res = stored();
    return res && savedValue(res, setting);
  };

  /** The caller may not see the settings. */
  const forbidden = () => hasStatus(stored.error, 403);

  return { stored, forbidden, shown, saveState, save, reload: refetch };
}
