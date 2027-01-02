// SPDX-License-Identifier: Apache-2.0
// The caller's own preferences (GET and PATCH /v1/me/preferences).
import { createSignal } from 'solid-js';
import {
  GetMyPreferencesResponseSchema,
  UpdateMyPreferencesRequestSchema,
  UpdateMyPreferencesResponseSchema,
  fromWireJson,
  toWireJson,
  type GetMyPreferencesResponse,
  type UpdateMyPreferencesRequest,
  type UpdateMyPreferencesResponse,
} from '@workfort/proto';
import { flowAPI } from '../client';
import { createResource } from '../lib/resource';

type JsonValue = Parameters<typeof fromWireJson>[1];

/** How soon an item must be due to count on the action badge and to show on the Action Queue at first, in seconds; null is no limit. */
export type BadgeWindow = number | null;

function badgeWindow(res: GetMyPreferencesResponse | UpdateMyPreferencesResponse): BadgeWindow {
  const d = res.preferences?.badgeDueWithin;
  return d ? Number(d.seconds) + d.nanos / 1e9 : null;
}

function updateRequest(window: BadgeWindow): UpdateMyPreferencesRequest {
  return fromWireJson(
    UpdateMyPreferencesRequestSchema,
    window === null
      ? { clear_badge_due_within: true }
      : // toFixed: never exponent notation, which ProtoJSON durations don't allow.
        { preferences: { badge_due_within: `${window.toFixed(9)}s` } },
  );
}

export const preferencesAPI = {
  getBadgeWindow: async (): Promise<BadgeWindow> =>
    badgeWindow(fromWireJson(GetMyPreferencesResponseSchema, await flowAPI.get<JsonValue>('/v1/me/preferences'))),
  /** Saves the window and returns what Flow stored. */
  setBadgeWindow: async (window: BadgeWindow): Promise<BadgeWindow> => {
    const body = toWireJson(UpdateMyPreferencesRequestSchema, updateRequest(window));
    return badgeWindow(
      fromWireJson(UpdateMyPreferencesResponseSchema, await flowAPI.patch<JsonValue>('/v1/me/preferences', body)),
    );
  },
};

export type SaveState =
  | { kind: 'idle' }
  | { kind: 'saving'; window: BadgeWindow }
  | { kind: 'saved' }
  /** `window` is the choice that Flow did not take. */
  | { kind: 'failed'; window: BadgeWindow };

/** The stored badge window and its saver; `onSaved` runs after each successful save. */
export function createBadgeWindowStore(onSaved: () => void) {
  const [stored, { mutate, refetch }] = createResource<BadgeWindow>(preferencesAPI.getBadgeWindow);
  const [saveState, setSaveState] = createSignal<SaveState>({ kind: 'idle' });

  // One save at a time, so the last choice made is the one Flow keeps.
  let queued: { window: BadgeWindow } | undefined;
  let saving = false;

  async function save(next: BadgeWindow): Promise<void> {
    queued = { window: next };
    setSaveState({ kind: 'saving', window: next });
    if (saving) return;
    saving = true;
    let result: SaveState = { kind: 'idle' };
    while (queued) {
      const { window }: { window: BadgeWindow } = queued;
      queued = undefined;
      try {
        const now = await preferencesAPI.setBadgeWindow(window);
        mutate(() => now);
        result = { kind: 'saved' };
        onSaved();
      } catch {
        result = { kind: 'failed', window };
      }
    }
    saving = false;
    setSaveState(result);
  }

  /** The choice on screen: the one being saved, else the stored one; undefined until loaded. */
  const shown = (): BadgeWindow | undefined => {
    const s = saveState();
    return s.kind === 'saving' ? s.window : stored();
  };

  return { stored, shown, saveState, save, reload: refetch };
}
