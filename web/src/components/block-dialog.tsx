// SPDX-License-Identifier: Apache-2.0
// Asks what an item waits for before it is blocked.
import { Show } from 'solid-js';
import { eventValue, listen } from '../lib/events';
import { releaseFocus, releaseFocusOnCleanup } from '../lib/release-focus';

const QUESTION = 'What are you waiting for?';

interface Props {
  open: boolean;
  reason: string;
  busy: boolean;
  /** Why the item could not be blocked. */
  error?: string;
  onReason: (reason: string) => void;
  /** Only called with a reason. */
  onBlock: () => void;
  onCancel: () => void;
}

export function BlockDialog(props: Props) {
  let dialog: HTMLElement | undefined;
  const ready = () => props.reason.trim() !== '' && !props.busy;
  const submit = () => {
    if (ready()) props.onBlock();
  };
  const cancel = () => {
    releaseFocus(dialog);
    props.onCancel();
  };
  return (
    <void-dialog
      size="sm"
      open={props.open || undefined}
      aria-label={QUESTION}
      data-block-dialog=""
      ref={[
        (el: HTMLElement) => {
          dialog = el;
        },
        listen('void-close', (e: Event) => {
          if (props.busy) e.preventDefault();
          // Also fired after its owner closed it.
          else if (props.open) cancel();
        }),
      ]}
    >
      <Show when={props.open}>
        <void-dialog-body>
          <void-stack gap="inside" ref={releaseFocusOnCleanup()}>
            <void-field label={QUESTION} required>
              <void-input
                name="block-reason"
                required
                autofocus
                value={props.reason}
                disabled={props.busy}
                ref={[
                  listen('void-input', (e: Event) => props.onReason(eventValue(e))),
                  listen('keydown', (e: KeyboardEvent) => {
                    if (e.key === 'Enter' && !e.isComposing) submit();
                  }),
                ]}
              ></void-input>
            </void-field>
            <Show when={props.error}>
              <void-banner color="error"><void-banner-description>{props.error}</void-banner-description></void-banner>
            </Show>
          </void-stack>
        </void-dialog-body>
        <void-dialog-actions>
          <void-button variant="outline" data-action="cancel-block" disabled={props.busy} onClick={cancel}>Cancel</void-button>
          <void-button variant="outline" data-action="confirm-block" disabled={!ready()} onClick={submit}>Block</void-button>
        </void-dialog-actions>
      </Show>
    </void-dialog>
  );
}
