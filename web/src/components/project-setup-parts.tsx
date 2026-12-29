// SPDX-License-Identifier: Apache-2.0
// Pieces that the project wizard and a running setup share.
import { Show } from 'solid-js';
import { eventValue, listen } from '../lib/events';
import type { Status } from '../lib/project-setup';

export function StatusBadge(props: { status: Status | undefined; name: string }) {
  return (
    <Show when={props.status}>
      {(s) => <void-badge size="sm" color={s().color} data-status={props.name}>{s().text}</void-badge>}
    </Show>
  );
}

/** The token is a property and never an attribute, so it isn't in the page's markup. */
export function TokenField(props: { token: string; onToken: (token: string) => void }) {
  return (
    <void-field label="GitHub token" helper="Sent only to Combine. Never sent to Flow.">
      <void-input
        type="password"
        name="token"
        autocomplete="off"
        prop:value={props.token}
        ref={listen('void-input', (e: Event) => props.onToken(eventValue(e)))}
      />
    </void-field>
  );
}
