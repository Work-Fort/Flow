// SPDX-License-Identifier: Apache-2.0
import { Show } from 'solid-js';
import { adoptStyles } from '../lib/adopt-styles';

const CSS = `
.flow-blocked { display: flex; align-items: baseline; gap: var(--void-space-2); min-inline-size: 0; margin-block: var(--void-space-1); }
.flow-blocked > void-badge { flex: none; }
.flow-blocked > [data-void-type] { display: -webkit-box; -webkit-box-orient: vertical; -webkit-line-clamp: 2; overflow: hidden; overflow-wrap: anywhere; min-inline-size: 0; }
`;

/** The tag of a blocked item with what it waits for. */
export function BlockedNote(props: { reason?: string }) {
  adoptStyles(CSS);
  return (
    <span class="flow-blocked" data-blocked-note="">
      <void-badge size="sm" color="error" data-cue="blocked">Blocked</void-badge>
      <Show when={props.reason}>
        <span data-void-type="caption" title={props.reason}>{props.reason}</span>
      </Show>
    </span>
  );
}
