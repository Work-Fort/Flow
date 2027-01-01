// SPDX-License-Identifier: Apache-2.0
// Pieces that the project wizard and a running setup share.
import { Show } from 'solid-js';
import { eventChecked, eventValue, listen } from '../lib/events';
import type { Status } from '../lib/project-setup';

export function StatusBadge(props: { status: Status | undefined; name: string }) {
  return (
    <Show when={props.status}>
      {(s) => <void-badge size="sm" color={s().color} data-status={props.name}>{s().text}</void-badge>}
    </Show>
  );
}

/** The token is a property and never an attribute, so it isn't in the page's markup. */
export function TokenField(props: { token: string; required?: boolean; onToken: (token: string) => void }) {
  return (
    <void-field label="GitHub token" required={props.required}>
      <void-input
        type="password"
        name="token"
        autocomplete="off"
        required={props.required}
        prop:value={props.token}
        ref={listen('void-input', (e: Event) => props.onToken(eventValue(e)))}
      />
      <void-field-helper>Sent only to Assets. Never sent to Workflows.</void-field-helper>
    </void-field>
  );
}

interface CaptionedCheckboxProps {
  label: string;
  caption: string;
  name: string;
  checked: boolean;
  disabled?: boolean;
  onChange: (checked: boolean) => void;
}

export function CaptionedCheckbox(props: CaptionedCheckboxProps) {
  return (
    <void-field>
      <void-checkbox
        name={props.name}
        checked={props.checked}
        disabled={props.disabled}
        ref={listen('void-change', (e: Event) => props.onChange(eventChecked(e)))}
      >
        {props.label}
      </void-checkbox>
      <void-field-helper>{props.caption}</void-field-helper>
    </void-field>
  );
}
