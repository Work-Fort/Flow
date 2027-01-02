// SPDX-License-Identifier: Apache-2.0
// The caller's own preferences (GET and PATCH /v1/me/preferences).
import { createSignal, runWithOwner } from 'solid-js';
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
import { flowAPI, getAPIBase } from '../client';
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

/** What a board shows: items of active milestones, or all items. */
export type WorkspaceScope = 'active' | 'all';

/** How the user set up the UI; what is not set has its default. */
interface UIPreferences {
  discussionHidden?: boolean;
  /** By instance ID. */
  views: Record<string, string>;
  scopes: Record<string, string>;
}

function uiPreferences(res: GetMyPreferencesResponse | UpdateMyPreferencesResponse): UIPreferences {
  const p = res.preferences;
  return { discussionHidden: p?.quickViewDiscussionHidden, views: { ...p?.workspaceViews }, scopes: { ...p?.workspaceScopes } };
}

const merged = (a: UIPreferences, b: UIPreferences): UIPreferences => ({
  discussionHidden: b.discussionHidden ?? a.discussionHidden,
  views: { ...a.views, ...b.views },
  scopes: { ...a.scopes, ...b.scopes },
});

/** `a` without what `b` sets. */
const without = (a: UIPreferences, b: UIPreferences): UIPreferences => {
  const rest = (m: Record<string, string>, drop: Record<string, string>) => Object.fromEntries(Object.entries(m).filter(([k]) => !(k in drop)));
  return {
    discussionHidden: b.discussionHidden === undefined ? a.discussionHidden : undefined,
    views: rest(a.views, b.views),
    scopes: rest(a.scopes, b.scopes),
  };
};

const isEmpty = (p: UIPreferences) => p.discussionHidden === undefined && Object.keys({ ...p.views, ...p.scopes }).length === 0;

const nothing = (): UIPreferences => ({ views: {}, scopes: {} });

function createUIPreferencesStore() {
  // Flow's answer, and over it the choices it has not stored yet. A choice that
  // cannot be saved lasts as long as the page; it is not sent again, as a
  // refused one would make the saves after it fail too.
  let stored = nothing();
  let failed = nothing();
  let unsaved = nothing();
  let sending = nothing();
  let saving = false;
  let loads = 0;
  let saves = 0;
  const [shown, setShown] = createSignal<UIPreferences>(nothing(), { ownedWrite: true });
  const [ready, setReady] = createSignal(false, { ownedWrite: true });
  const publish = () => setShown([failed, sending, unsaved].reduce(merged, stored));

  /** Reads what Flow stores, such as a choice made on another device. */
  async function load(): Promise<void> {
    const id = ++loads;
    const before = saves;
    try {
      const res = fromWireJson(GetMyPreferencesResponseSchema, await flowAPI.get<JsonValue>('/v1/me/preferences'));
      // The answer to a save that ended meanwhile is newer.
      if (id === loads && before === saves) {
        stored = uiPreferences(res);
        publish();
      }
    } catch {
      /* The defaults, or what was read before, stay. */
    }
    if (id === loads) setReady(true);
  }

  async function save(change: Partial<UIPreferences>): Promise<void> {
    unsaved = merged(unsaved, { ...nothing(), ...change });
    publish();
    // One save at a time, so the last choice made is the one Flow keeps.
    if (saving) return;
    saving = true;
    let pending = true;
    while (pending) {
      sending = unsaved;
      unsaved = nothing();
      try {
        const body = toWireJson(
          UpdateMyPreferencesRequestSchema,
          fromWireJson(UpdateMyPreferencesRequestSchema, {
            preferences: {
              ...(sending.discussionHidden === undefined ? {} : { quick_view_discussion_hidden: sending.discussionHidden }),
              workspace_views: sending.views,
              workspace_scopes: sending.scopes,
            },
          }),
        );
        stored = uiPreferences(fromWireJson(UpdateMyPreferencesResponseSchema, await flowAPI.patch<JsonValue>('/v1/me/preferences', body)));
        failed = without(failed, sending);
        saves++;
      } catch {
        failed = merged(failed, sending);
      }
      sending = nothing();
      pending = !isEmpty(unsaved);
      publish();
    }
    saving = false;
  }

  return {
    load,
    /** Whether Flow answered, or could not: what is shown is no longer a guess. */
    ready,
    discussionHidden: () => shown().discussionHidden ?? false,
    setDiscussionHidden: (hidden: boolean) => void save({ discussionHidden: hidden }),
    /** The view chosen for a board, null for none. */
    view: (instanceId: string): string | null => shown().views[instanceId] ?? null,
    setView: (instanceId: string, view: string) => void save({ views: { [instanceId]: view } }),
    scope: (instanceId: string): WorkspaceScope => (shown().scopes[instanceId] === 'all' ? 'all' : 'active'),
    setScope: (instanceId: string, scope: WorkspaceScope) => void save({ scopes: { [instanceId]: scope } }),
  };
}

export type UIPreferencesStore = ReturnType<typeof createUIPreferencesStore>;

const stores = new Map<string, UIPreferencesStore>();

/** The user's UI preferences in this Fort, shared by every component and read again by each that opens. */
export function useUIPreferences(): UIPreferencesStore {
  const key = getAPIBase();
  let store = stores.get(key);
  if (!store) {
    // It outlives the component that asked for it.
    store = runWithOwner(null, createUIPreferencesStore);
    stores.set(key, store);
  }
  void store.load();
  return store;
}

/** Forgets what was read and chosen (tests). */
export function resetUIPreferences(): void {
  stores.clear();
}
