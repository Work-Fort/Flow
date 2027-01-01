// SPDX-License-Identifier: Apache-2.0
import { timestampDate } from '@bufbuild/protobuf/wkt';
import type { GetRuntimeSettingsResponse } from '@workfort/proto';
import { For, Show } from 'solid-js';
import { formatDateTime } from '../lib/datetime';
import { applyNotices, createRuntimeSettingsStore, type SettingValue, type ToggleSetting } from '../stores/runtime-settings';
import { NexusSettingsSection } from './runtime-settings-nexus';
import { WorkerLimitRow } from './runtime-settings-worker-limit';

const ON_OFF: [SettingValue, string][] = [['off', 'Off'], ['on', 'On']];

const SETTINGS: { key: ToggleSetting; label: string; caption: string; options: [SettingValue, string][] }[] = [
  {
    key: 'auto_switch',
    label: 'Account auto-switch',
    caption: 'Switch worker accounts automatically when quotas drop. Dry run only reports switches, though quota-reset rules still run.',
    options: [['off', 'Off'], ['dry-run', 'Dry run'], ['on', 'On']],
  },
  {
    key: 'wake_controller',
    label: 'Wake controller',
    caption: 'Wake sleeping agents automatically when mentioned or scheduled.',
    options: ON_OFF,
  },
  {
    key: 'advertise_notification_path',
    label: 'Advertise notification path',
    caption: "Report the Workflows notification endpoint in service discovery.",
    options: ON_OFF,
  },
];

/** When and by whom saved settings were changed; empty if neither is known. */
export function lastChanged(res: Pick<GetRuntimeSettingsResponse, 'updatedAt' | 'updatedBy'> | undefined): string {
  const at = res?.updatedAt ? ` ${formatDateTime(timestampDate(res.updatedAt).toISOString())}` : '';
  const by = res?.updatedBy ? ` by ${res.updatedBy}` : '';
  return at || by ? `Last changed${at}${by}` : '';
}

/** Flow's runtime settings, for those who may see them; nothing for anyone else. */
export function RuntimeSettingsSection() {
  const store = createRuntimeSettingsStore();
  const { stored, forbidden, shown, saveState, save, reload } = store;
  const loaded = () => stored() !== undefined;
  const notices = () => {
    const res = stored();
    return res ? applyNotices(res) : {};
  };

  function retrySave(setting: ToggleSetting) {
    const s = saveState(setting);
    if (s.kind === 'failed') void save(setting, s.value);
  }

  return (
    // Nothing while loading either: the section must not flash up for those who may not see it.
    <Show when={!forbidden() && (loaded() || !!stored.error)}>
      <void-section data-section="runtime-settings">
        <void-section-head>
          <h2>Runtime settings</h2>
        </void-section-head>
        <Show
          when={loaded()}
          fallback={
            <void-rows>
              <void-row>
                <void-row-text>
                  <span data-void-type="caption" role="alert">Could not load runtime settings.</span>
                </void-row-text>
                <void-button size="sm" variant="outline" onClick={() => void reload()}>
                  Try again
                </void-button>
              </void-row>
            </void-rows>
          }
        >
          <Show when={notices().all}>
            <span data-void-type="caption" data-notice="all" role="status">{notices().all}</span>
          </Show>
          <void-rows>
            <WorkerLimitRow store={store} />
            <For each={SETTINGS}>
              {(setting) => {
                const { key, label, caption, options } = setting;
                const kind = () => saveState(key).kind;
                return (
                  <void-row data-setting={key}>
                    <void-row-text>
                      <span>{label}</span>
                      <span data-void-type="caption">{caption}</span>
                      <span data-void-type="caption" role="status">
                        {notices()[key] ?? (kind() === 'saved' && !notices().all ? 'Saved' : '')}
                      </span>
                      <Show when={kind() === 'read-only'}>
                        <span data-void-type="caption" role="alert">You have view-only access to runtime settings.</span>
                      </Show>
                      <Show when={kind() === 'failed'}>
                        <span data-void-type="caption" role="alert">Could not save this setting.</span>
                      </Show>
                    </void-row-text>
                    <Show when={kind() === 'failed'}>
                      <void-button size="sm" variant="outline" onClick={() => retrySave(key)}>
                        Try again
                      </void-button>
                    </Show>
                    <void-select>
                      <select
                        aria-label={label}
                        onChange={(e: Event) => void save(key, (e.target as HTMLSelectElement).value as SettingValue)}
                      >
                        {/* A mode of a newer Flow: never shown as one of the others. */}
                        <Show when={shown(key) === undefined}>
                          <option value="" disabled selected>Unknown</option>
                        </Show>
                        {options.map(([value, text]) => (
                          <option value={value} selected={shown(key) === value}>{text}</option>
                        ))}
                      </select>
                    </void-select>
                  </void-row>
                );
              }}
            </For>
          </void-rows>
          <Show when={lastChanged(stored())}>
            <span data-void-type="caption" data-last-changed>{lastChanged(stored())}</span>
          </Show>
        </Show>
      </void-section>
      <Show when={loaded()}>
        <NexusSettingsSection store={store} />
      </Show>
    </Show>
  );
}
