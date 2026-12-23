// SPDX-License-Identifier: Apache-2.0
import { For } from 'solid-js';

/** The tags of a work item, one chip each; nothing without tags. */
export function TagList(props: { tags?: readonly string[] }) {
  return <For each={props.tags ?? []}>{(tag) => <void-tag size="sm" data-tag={tag}>{tag}</void-tag>}</For>;
}
