// SPDX-License-Identifier: Apache-2.0
import { createSignal } from 'solid-js';
import { useBusy } from '../lib/busy';
import { eventChecked, listen } from '../lib/events';

interface Props {
  plaintext: string;
  onDismiss: () => void;
}

export function KeyRevealModal(props: Props) {
  const [acknowledged, setAcknowledged] = createSignal(false);

  // The key cannot be shown again, so stay busy until it is dismissed.
  useBusy(() => true);

  return (
    <void-card variant="bordered">
      <void-card-body>
        <void-stack gap="inside">
          <void-banner color="warning">
            <void-banner-title>Save your API key</void-banner-title>
            <void-banner-description>It will not be shown again.</void-banner-description>
          </void-banner>
          <void-code wrap>
            <void-code-title>API key</void-code-title>
            <void-code-copy>
              <button type="button">Copy to clipboard</button>
            </void-code-copy>
            <pre><code>{props.plaintext}</code></pre>
          </void-code>
          <void-checkbox
            checked={acknowledged()}
            ref={listen('void-change', (e: Event) => setAcknowledged(eventChecked(e)))}
          >
            I have saved this key in a secure location.
          </void-checkbox>
        </void-stack>
      </void-card-body>
      <void-card-footer>
        <void-actions justify="end">
          <void-button variant="filled" disabled={!acknowledged()} onClick={() => { if (acknowledged()) props.onDismiss(); }}>
            I have saved it
          </void-button>
        </void-actions>
      </void-card-footer>
    </void-card>
  );
}
