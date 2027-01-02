// SPDX-License-Identifier: Apache-2.0
import { For, Show } from 'solid-js';
import { fromOptionValue, toOptionValue, windowOptions } from '../lib/badge-window';
import { createBadgeWindowStore } from '../stores/preferences';
import { TrustedNexusOriginsSection } from './nexus-origins';
import { RuntimeSettingsSection } from './runtime-settings';

/** The card around the row has the lines and the space. */
const FRAMED = { '--void-rows-rule-edge': '0', '--void-rows-padding': '0' };

const LABEL = 'Show items that are due within';

/** The caller's own Flow settings, and Flow's runtime settings and trusted Nexus servers for those who may see them. */
export function SettingsView(props: { onBadgeWindowSaved: () => void }) {
  const { stored, shown, saveState, save, reload } = createBadgeWindowStore(() => props.onBadgeWindowSaved());
  const loaded = () => stored() !== undefined;
  const loadFailed = () => !loaded() && !!stored.error;

  function retrySave() {
    const s = saveState();
    if (s.kind === 'failed') void save(s.window);
  }

  return (
    <>
      <void-page-head>
        <h1>Settings</h1>
      </void-page-head>
      <void-section>
        <void-section-head>
          <h2>Action Queue</h2>
        </void-section-head>
        <Show when={loaded() || loadFailed()} fallback={<void-skeleton shape="text" />}>
          <void-card>
            <void-card-body>
              <void-rows data-setting="badge-window" style={FRAMED}>
                <void-row>
                  <void-row-text>
                    <span>{LABEL}</span>
                    <Show when={loaded()} fallback={<span data-void-type="caption" role="alert">Could not load this setting.</span>}>
                      <span data-void-type="caption">Overdue items and items without a due date always show. You can look further ahead at any time.</span>
                    </Show>
                    <span data-void-type="caption" role="status">
                      {saveState().kind === 'saved' ? 'Saved' : ''}
                    </span>
                    <Show when={saveState().kind === 'failed'}>
                      <span data-void-type="caption" role="alert">Could not save this setting.</span>
                    </Show>
                  </void-row-text>
                  <Show when={loadFailed() || saveState().kind === 'failed'}>
                    <void-button size="sm" variant="outline" onClick={() => (loaded() ? retrySave() : void reload())}>
                      Try again
                    </void-button>
                  </Show>
                  <Show when={loaded()}>
                    <void-select>
                      <select
                        aria-label={LABEL}
                        onChange={(e: Event) => void save(fromOptionValue((e.target as HTMLSelectElement).value))}
                      >
                        <For each={windowOptions(stored() ?? null)} keyed={(o) => o.value}>
                          {(o) => (
                            <option value={o().value} selected={o().value === toOptionValue(shown() ?? null)}>
                              {o().label}
                            </option>
                          )}
                        </For>
                      </select>
                    </void-select>
                  </Show>
                </void-row>
              </void-rows>
            </void-card-body>
          </void-card>
        </Show>
      </void-section>
      <RuntimeSettingsSection />
      <TrustedNexusOriginsSection />
    </>
  );
}
