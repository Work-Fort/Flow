// SPDX-License-Identifier: GPL-2.0-only
import { createResource, createSignal, Show } from 'solid-js';
import { createBot, deleteBot, getBot, rotateBotKey, type Bot, type BotPlaintextOutput } from '../stores/bots';
import { BotCreateDialog } from './bot-create-dialog';
import { KeyRevealModal } from './key-reveal-modal';

interface Props {
  projectId: string;
}

export function BotPanel(props: Props) {
  const [bot, { refetch }] = createResource<Bot | null>(
    () => getBot(props.projectId)
  );
  const [createOpen, setCreateOpen] = createSignal(false);
  const [deleteOpen, setDeleteOpen] = createSignal(false);
  const [revealKey, setRevealKey] = createSignal<string | null>(null);

  async function handleCreateBot(body: Parameters<typeof createBot>[1]) {
    const result: BotPlaintextOutput = await createBot(props.projectId, body);
    setCreateOpen(false);
    if (result.plaintext_api_key) {
      setRevealKey(result.plaintext_api_key);
    } else {
      refetch();
    }
  }

  async function handleRotate() {
    const result: BotPlaintextOutput = await rotateBotKey(props.projectId);
    if (result.plaintext_api_key) {
      setRevealKey(result.plaintext_api_key);
    } else {
      refetch();
    }
  }

  async function handleDelete() {
    await deleteBot(props.projectId);
    setDeleteOpen(false);
    refetch();
  }

  return (
    <div style="margin-top: 1rem;">
      <h3 style="margin: 0 0 0.5rem;">Bot Identity</h3>

      <Show when={revealKey()}>
        <KeyRevealModal
          plaintext={revealKey()!}
          onDismiss={() => { setRevealKey(null); refetch(); }}
        />
      </Show>

      <Show when={!revealKey()}>
        <Show when={bot.loading}>
          <void-skeleton shape="text" />
        </Show>
        <Show when={bot.error}>
          <void-banner color="error">
            <void-banner-description>Failed to load bot</void-banner-description>
          </void-banner>
        </Show>
        <Show when={!bot.loading && !bot.error}>
          <Show
            when={bot()}
            fallback={
              <div>
                <p class="flow-muted">No bot configured for this project.</p>
                <void-button variant="outline" on:click={() => setCreateOpen(true)}>Create Bot</void-button>
              </div>
            }
          >
            <div>
              <dl class="flow-dl">
                <dt>Key ID</dt>
                <dd>{bot()!.api_key_id ?? '—'}</dd>
                <dt>Roles</dt>
                <dd>{(bot()!.hive_role_assignments ?? []).join(', ') || '—'}</dd>
              </dl>
              <void-actions>
                <void-button variant="ghost" on:click={handleRotate}>Rotate Key</void-button>
                <void-button variant="ghost" color="error" on:click={() => setDeleteOpen(true)}>Delete Bot</void-button>
              </void-actions>
            </div>
          </Show>
        </Show>
      </Show>

      <BotCreateDialog
        open={createOpen()}
        onSubmit={handleCreateBot}
        onClose={() => setCreateOpen(false)}
      />

      <void-dialog open={deleteOpen() || undefined} size="sm" on:void-close={() => setDeleteOpen(false)}>
        <void-dialog-title>Delete Bot</void-dialog-title>
        <void-dialog-description>
          Remove the bot from this project? Its scoped API key will no longer authenticate.
        </void-dialog-description>
        <void-dialog-actions>
          <void-button variant="ghost" on:click={() => setDeleteOpen(false)}>Cancel</void-button>
          <void-button variant="filled" color="error" on:click={handleDelete}>Delete</void-button>
        </void-dialog-actions>
      </void-dialog>
    </div>
  );
}
