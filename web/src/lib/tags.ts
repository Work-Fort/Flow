// SPDX-License-Identifier: Apache-2.0
import type { WorkItem } from '../stores/work-items';

/** The tags typed as a list separated by commas or spaces: lowercase, sorted, unique. */
export function parseTags(text: string): string[] {
  const tags = text.toLowerCase().split(/[\s,]+/).filter(Boolean);
  return [...new Set(tags)].sort();
}

/** The tags on `items`, sorted. */
export function tagsInUse(items: readonly WorkItem[]): string[] {
  return [...new Set(items.flatMap((i) => i.tags ?? []))].sort();
}
