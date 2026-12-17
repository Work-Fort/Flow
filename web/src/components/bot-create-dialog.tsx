// SPDX-License-Identifier: Apache-2.0
import { createSignal, Show } from 'solid-js';
import { useBusy } from '../lib/busy';
import type { CreateBotBody } from '../stores/bots';
import { listen } from '../lib/events';

interface Props {
  open: boolean;
  onSubmit: (body: CreateBotBody) => Promise<void>;
  onClose: () => void;
}

export function BotCreateDialog(props: Props) {
  const [byo, setByo] = createSignal(false);
  const [apiKey, setApiKey] = createSignal('');
  const [apiKeyId, setApiKeyId] = createSignal('');
  const [roles, setRoles] = createSignal('');
  const [submitting, setSubmitting] = createSignal(false);

  useBusy(() => props.open);

  function inputVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLInputElement).value;
  }

  async function handleSubmit() {
    setSubmitting(true);
    try {
      const body: CreateBotBody = {
        hive_role_assignments: roles().split(',').map((r) => r.trim()).filter(Boolean),
        bring_your_own_key: byo(),
        api_key: byo() ? apiKey() : undefined,
        api_key_id: byo() ? apiKeyId() : undefined,
      };
      await props.onSubmit(body);
      setRoles('');
      setApiKey('');
      setApiKeyId('');
      setByo(false);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <void-dialog open={props.open || undefined} ref={listen('void-close', props.onClose)}>
      <void-dialog-title>Create Bot</void-dialog-title>
      <void-dialog-body>
        <void-stack gap="inside">
          <void-field label="Hive role assignments">
            <void-input
              placeholder="developer, reviewer"
              value={roles()}
              ref={listen('void-input', (e: Event) => setRoles(inputVal(e)))}
              onInput={(e: Event) => setRoles(inputVal(e))}
            />
          </void-field>
          <details>
            <summary class="flow-muted" style="cursor: pointer;">Advanced — bring your own key</summary>
            <void-stack gap="tight" style="margin-top: 0.5rem;">
              <label style="display: flex; align-items: center; gap: 0.5rem;">
                <input
                  type="checkbox"
                  checked={byo()}
                  onChange={(e: Event) => setByo((e.target as HTMLInputElement).checked)}
                />
                Use existing scoped API key
              </label>
              <Show when={byo()}>
                <void-field label="Scoped API key">
                  <void-input
                    placeholder="flk_..."
                    value={apiKey()}
                    ref={listen('void-input', (e: Event) => setApiKey(inputVal(e)))}
                    onInput={(e: Event) => setApiKey(inputVal(e))}
                  />
                </void-field>
                <void-field label="API key ID (optional)">
                  <void-input
                    placeholder="flk_..."
                    value={apiKeyId()}
                    ref={listen('void-input', (e: Event) => setApiKeyId(inputVal(e)))}
                    onInput={(e: Event) => setApiKeyId(inputVal(e))}
                  />
                </void-field>
              </Show>
            </void-stack>
          </details>
        </void-stack>
      </void-dialog-body>
      <void-dialog-actions>
        <void-button variant="ghost" onClick={props.onClose}>Cancel</void-button>
        <void-button variant="filled" onClick={handleSubmit} disabled={submitting()}>
          {submitting() ? 'Creating…' : 'Create Bot'}
        </void-button>
      </void-dialog-actions>
    </void-dialog>
  );
}
