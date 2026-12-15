// SPDX-License-Identifier: Apache-2.0
import { createSignal } from 'solid-js';
import { useBusy } from '../lib/busy';

interface Props {
  plaintext: string;
  onDismiss: () => void;
}

export function KeyRevealModal(props: Props) {
  const [acknowledged, setAcknowledged] = createSignal(false);

  // The key cannot be shown again, so stay busy until it is dismissed.
  useBusy(() => true);

  function copyToClipboard() {
    navigator.clipboard?.writeText(props.plaintext).catch(() => {});
  }

  return (
    <div class="flow-key-box">
      <p style="font-weight: bold; margin-top: 0;">Save your API key — it will not be shown again.</p>
      <code class="flow-key-code">{props.plaintext}</code>
      <void-button variant="ghost" on:click={copyToClipboard}>
        Copy to clipboard
      </void-button>
      <div style="margin-top: 1rem;">
        <label style="display: flex; align-items: center; gap: 0.5rem;">
          <input
            type="checkbox"
            checked={acknowledged()}
            on:change={(e: Event) => setAcknowledged((e.target as HTMLInputElement).checked)}
          />
          I have saved this key in a secure location.
        </label>
      </div>
      <div style="margin-top: 1rem; display: flex; justify-content: flex-end;">
        <void-button variant="filled" disabled={!acknowledged()} on:click={() => { if (acknowledged()) props.onDismiss(); }}>
          I have saved it
        </void-button>
      </div>
    </div>
  );
}
