// SPDX-License-Identifier: Apache-2.0
// What blocked items wait for.
import { isBlockedStep } from './blocked-step';
import { createResource } from './resource';
import { workItemsAPI, type WorkItemHistoryEntry } from '../stores/work-items';

/** Why the item is blocked: the reason of its latest move to the blocked step. */
export function blockReason(history: readonly WorkItemHistoryEntry[] | null | undefined): string {
  let last: WorkItemHistoryEntry | undefined;
  for (const h of history ?? []) if (isBlockedStep(h.to_step_id) && (!last || h.timestamp >= last.timestamp)) last = h;
  return last?.reason?.trim() ?? '';
}

/** Histories read at once. */
const AT_ONCE = 6;

/**
 * The reasons of the blocked items among `rows`, by item ID. Neither a search row
 * nor an item has its reason, so each comes from the item's history. Rows are
 * read again when `version` changes; an item whose history can't be read has none.
 */
export function createBlockReasons(blockedIds: () => readonly string[], version: () => unknown = () => 0) {
  const [reasons] = createResource(
    () => {
      const ids = [...new Set(blockedIds())].sort();
      return ids.length > 0 && JSON.stringify([ids, version()]);
    },
    async (key) => {
      const [ids] = JSON.parse(key) as [string[]];
      const out = new Map<string, string>();
      const queue = [...ids];
      await Promise.all(
        Array.from({ length: Math.min(AT_ONCE, ids.length) }, async () => {
          for (let id = queue.shift(); id !== undefined; id = queue.shift()) {
            const reason = blockReason(await workItemsAPI.history(id).catch(() => undefined));
            if (reason) out.set(id, reason);
          }
        })
      );
      return out;
    }
  );
  return (id: string) => reasons()?.get(id) ?? '';
}
