// SPDX-License-Identifier: Apache-2.0
// The reactions of the Chat (Sharkfin) message that a comment's notice became.
// There is one set of reactions, kept by Sharkfin: every call goes straight to it
// with the viewer's own session, so the viewer sees and changes here exactly what
// they may in Chat. Flow is never asked instead.
import {
  AddReactionResponseSchema,
  BatchListReactionsRequestSchema,
  BatchListReactionsResponseSchema,
  CustomMediaKind,
  CustomMediaScope,
  GetSessionResponseSchema,
  ListCustomMediaResponseSchema,
  ListReactionsResponseSchema,
  type CustomMediaAsset,
  type ListCustomMediaResponse,
  type ReactionGroup,
} from '@workfort/proto';
import type { Comment } from '../stores/media';
import { decodeWire, encodeWire } from './wire';

/** Chat's quick row, above the full emoji picker. */
export const QUICK_REACTIONS = ['👍', '👀', '🎉', '❤️', '🚀', '✅'];

/** What to react with: an emoji, or a custom emoji by its ID. */
export type ReactionSelector = string | { customEmojiId: string };

/** An answer other than 2xx. */
export class SharkfinAPIError extends Error {
  constructor(readonly status: number) {
    super(`Sharkfin answered ${status}`);
    this.name = 'SharkfinAPIError';
  }
}

/** Whether the viewer may not see the message, or it is gone. */
export const isDenied = (err: unknown): boolean => err instanceof SharkfinAPIError && [401, 403, 404].includes(err.status);

/** The Chat message with the comment's reactions, or undefined when there is none. */
export function reactionMessage(c: Pick<Comment, 'deleted' | 'sharkfin_notice'>): number | undefined {
  return (!c.deleted && c.sharkfin_notice?.message_id) || undefined;
}

/** Tells reactions apart: a custom emoji by its ID, never by its name. */
export const reactionKey = (selector: ReactionSelector): string =>
  typeof selector === 'string' ? selector : `custom:${selector.customEmojiId}`;

/** What to toggle for a group, or undefined when the viewer may not know which emoji it is. */
export function groupSelector(group: ReactionGroup): ReactionSelector | undefined {
  if (group.customEmojiId) return { customEmojiId: group.customEmojiId };
  return group.customEmoji ? undefined : group.emoji;
}

/** Who reacted, as Chat words it. */
export function formatReactors(users: readonly string[]): string {
  if (users.length <= 1) return users[0] ?? '';
  if (users.length === 2) return `${users[0]} and ${users[1]}`;
  if (users.length <= 5) return `${users.slice(0, -1).join(', ')}, and ${users[users.length - 1]}`;
  return `${users.slice(0, 4).join(', ')} +${users.length - 4} more`;
}

/** The custom emojis as `<void-emoji-picker>` takes them. Names repeat across teams, so the ID is what it gives back. */
export function pickerEntries(base: string, assets: readonly CustomMediaAsset[]) {
  const uses = new Map<string, number>();
  for (const a of assets) uses.set(a.name, (uses.get(a.name) ?? 0) + 1);
  return assets
    .filter((a) => a.mediaUrl)
    .map((a) => {
      const team = a.scope === CustomMediaScope.TEAM ? 'Team' : undefined;
      return {
        value: a.id,
        label: uses.get(a.name)! > 1 ? `${a.name} (${team ?? 'Fort'})` : a.name,
        keywords: [a.altText],
        src: base + a.mediaUrl,
        ...(a.stillUrl ? { still: base + a.stillUrl } : {}),
        ...(team ? { category: team } : {}),
      };
    });
}

const enc = encodeURIComponent;

async function request(method: string, url: string): Promise<unknown> {
  const res = await fetch(url, { method, credentials: 'same-origin', headers: { accept: 'application/json' } });
  if (!res.ok) throw new SharkfinAPIError(res.status);
  return res.json();
}

/** The most messages that Chat takes in one batch. */
const BATCH_MAX = 100;

const viewers = new Map<string, Promise<string>>();

/** The calls for reactions, as the viewer. */
export function sharkfinReactionsAPI(base: string) {
  const reactions = (messageId: number) => `${base}/api/v1/messages/${messageId}/reactions`;
  return {
    /** The viewer's name in Chat. Asked for once, and again after a failure. */
    viewer(): Promise<string> {
      let asked = viewers.get(base);
      if (!asked) {
        asked = request('GET', `${base}/api/v1/auth/session`).then((raw) => {
          const name = decodeWire(GetSessionResponseSchema, raw).identity?.username;
          if (!name) throw new SharkfinAPIError(401);
          return name;
        });
        viewers.set(base, asked);
        asked.catch(() => viewers.delete(base));
      }
      return asked;
    },

    list: async (messageId: number): Promise<ReactionGroup[]> =>
      decodeWire(ListReactionsResponseSchema, await request('GET', reactions(messageId))).reactions,

    /** The reactions of up to `BATCH_MAX` messages, by message. One that is gone or that the viewer may not read is left out. */
    async listBatch(messageIds: readonly number[]): Promise<Map<number, ReactionGroup[]>> {
      const res = await fetch(`${base}/api/v1/messages/reactions/batch`, {
        method: 'POST',
        credentials: 'same-origin',
        cache: 'no-store',
        headers: { accept: 'application/json', 'content-type': 'application/json' },
        body: JSON.stringify(encodeWire(BatchListReactionsRequestSchema, { messageIds: messageIds.map(BigInt) })),
      });
      if (!res.ok) throw new SharkfinAPIError(res.status);
      const { messages } = decodeWire(BatchListReactionsResponseSchema, await res.json());
      return new Map(messages.map((m) => [Number(m.messageId), m.reactions]));
    },

    /** Adds or removes the viewer's reaction and returns all there are now. Repeating it changes nothing. */
    async set(messageId: number, selector: ReactionSelector, on: boolean): Promise<ReactionGroup[]> {
      const which = typeof selector === 'string' ? enc(selector) : `custom/${enc(selector.customEmojiId)}`;
      return decodeWire(AddReactionResponseSchema, await request(on ? 'PUT' : 'DELETE', `${reactions(messageId)}/${which}`)).reactions;
    },

    /** One page of the custom emojis that the viewer may use. */
    async customEmojis(query: string, cursor: string): Promise<ListCustomMediaResponse> {
      const q = new URLSearchParams({ kind: `CUSTOM_MEDIA_KIND_${CustomMediaKind[CustomMediaKind.EMOJI]}`, limit: '60' });
      if (query) q.set('q', query);
      if (cursor) q.set('cursor', cursor);
      return decodeWire(ListCustomMediaResponseSchema, await request('GET', `${base}/api/v1/custom-media?${q}`));
    },
  };
}

export type SharkfinReactionsAPI = ReturnType<typeof sharkfinReactionsAPI>;

/** The message was not asked for: Chat has no batches, and its row is not in view. */
export class NotReadError extends Error {}

/** A comment whose reactions are shown. */
export interface ReactionRow {
  inView(): boolean;
  /** Chat has answered for it, if only that the viewer may not see it. */
  loaded(): boolean;
  read(): void;
}

interface Waiting {
  messageId: number;
  wanted: () => boolean;
  resolve: (groups: ReactionGroup[]) => void;
  reject: (err: unknown) => void;
}

/**
 * Reads the reactions of one item's comments together: all of them once the
 * first is in view, and again when the window gets the focus. A Chat without
 * batches is asked for each comment in view by itself.
 */
export function createReactionReads(base: string) {
  const api = sharkfinReactionsAPI(base);
  const rows = new Set<ReactionRow>();
  let batches = true;
  let waiting: Waiting[] = [];

  function readOne(w: Waiting) {
    if (w.wanted()) api.list(w.messageId).then(w.resolve, w.reject);
    else w.reject(new NotReadError());
  }

  async function readTogether(chunk: readonly Waiting[]) {
    if (!batches || chunk.length === 1) return chunk.forEach(readOne);
    try {
      const found = await api.listBatch(chunk.map((w) => w.messageId));
      for (const w of chunk) {
        const groups = found.get(w.messageId);
        if (groups) w.resolve(groups);
        // Left out: the same as the 404 for the message alone.
        else w.reject(new SharkfinAPIError(404));
      }
    } catch (err) {
      if (err instanceof SharkfinAPIError && (err.status === 404 || err.status === 405)) {
        batches = false;
        chunk.forEach(readOne);
      } else for (const w of chunk) w.reject(err);
    }
  }

  function flush() {
    const all = waiting;
    waiting = [];
    for (let i = 0; i < all.length; i += BATCH_MAX) void readTogether(all.slice(i, i + BATCH_MAX));
  }

  /** One listener for all rows, so that they are read in the same batch. */
  const refresh = () => {
    if (document.visibilityState !== 'visible') return;
    for (const row of rows) if (row.inView() || (batches && row.loaded())) row.read();
  };

  return {
    base,
    api,

    /** The message's reactions, read with the others asked for now. `wanted`: whether to ask for it even by itself. */
    list: (messageId: number, wanted: () => boolean): Promise<ReactionGroup[]> =>
      new Promise((resolve, reject) => {
        if (waiting.length === 0) queueMicrotask(flush);
        waiting.push({ messageId, wanted, resolve, reject });
      }),

    /** Adds a row; the result removes it. */
    join(row: ReactionRow): () => void {
      if (rows.size === 0) {
        window.addEventListener('focus', refresh);
        document.addEventListener('visibilitychange', refresh);
      }
      rows.add(row);
      return () => {
        rows.delete(row);
        if (rows.size > 0) return;
        window.removeEventListener('focus', refresh);
        document.removeEventListener('visibilitychange', refresh);
      };
    },

    /** The row came into view: reads it unless it was, and with it the others that were not. */
    show(row: ReactionRow) {
      if (row.loaded()) return;
      for (const r of batches ? rows : [row]) if (!r.loaded()) r.read();
    },
  };
}

export type ReactionReads = ReturnType<typeof createReactionReads>;

/** Forgets who the viewers are (tests). */
export const forgetViewers = () => viewers.clear();
