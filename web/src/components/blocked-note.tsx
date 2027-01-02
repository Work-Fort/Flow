// SPDX-License-Identifier: Apache-2.0
import { Show } from 'solid-js';
import { adoptStyles } from '../lib/adopt-styles';

const CSS = `
.flow-blocked { display: block; min-inline-size: 0; margin-block: var(--void-space-1); }
.flow-blocked > span { display: -webkit-box; -webkit-box-orient: vertical; -webkit-line-clamp: 2; overflow: hidden; overflow-wrap: anywhere; }
`;

/** What a blocked item waits for. That it is blocked, the list around it already says. */
export function BlockedNote(props: { reason?: string }) {
  adoptStyles(CSS);
  return (
    <Show when={props.reason}>
      <span class="flow-blocked" data-void-type="caption" data-blocked-note="">
        <span title={props.reason}>{props.reason}</span>
      </span>
    </Show>
  );
}
