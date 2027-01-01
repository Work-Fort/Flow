// SPDX-License-Identifier: Apache-2.0
import { createSignal, Show } from 'solid-js';
import { createResource } from '../lib/resource';
import { useBusy } from '../lib/busy';
import { createBot, deleteBot, getBot, rotateBotKey, type Bot, type BotPlaintextOutput } from '../stores/bots';
import { BotCreateDialog } from './bot-create-dialog';
import { KeyRevealModal } from './key-reveal-modal';
import { listen } from '../lib/events';

interface Props {
  projectId: string;
}

export function BotPanel(props: Props) {
  const [bot, { refetch }] = createResource<Bot | null, string>(
    () => props.projectId,
    getBot
  );
  const [createOpen, setCreateOpen] = createSignal(false);
  const [deleteOpen, setDeleteOpen] = createSignal(false);
  const [revealKey, setRevealKey] = createSignal<string | null>(null);

  // A reload while a key is being issued or shown would lose its one-time
  // plaintext. Covering both in one hold keeps the flag from blinking when
  // the request settles and the reveal opens in the same flush.
  const [issuing, setIssuing] = createSignal(0);
  useBusy(() => issuing() > 0 || revealKey() !== null);

  async function issueKey(request: () => Promise<BotPlaintextOutput>) {
    setIssuing((n) => n + 1);
    try {
      const result = await request();
      setCreateOpen(false);
      if (result.plaintext_api_key) {
        setRevealKey(result.plaintext_api_key);
      } else {
        refetch();
      }
    } finally {
      setIssuing((n) => n - 1);
    }
  }

  const handleCreateBot = (body: Parameters<typeof createBot>[1]) =>
    issueKey(() => createBot(props.projectId, body));
  const handleRotate = () => issueKey(() => rotateBotKey(props.projectId));

  async function handleDelete() {
    await deleteBot(props.projectId);
    setDeleteOpen(false);
    refetch();
  }

  return (
    <void-section>
      <void-section-head>
        <h2>Bot Identity</h2>
      </void-section-head>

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
              <void-empty bordered size="sm">
                <h3>No bot configured</h3>
                <p>Create a bot to give this project a scoped Workflows API identity.</p>
                <void-actions>
                  <void-button variant="outline" onClick={() => setCreateOpen(true)}>Create Bot</void-button>
                </void-actions>
              </void-empty>
            }
          >
            <void-description-list justify="start">
              <dl>
                <div><dt>Key ID</dt><dd>{bot()!.api_key_id ?? 'None'}</dd></div>
                <div><dt>Roles</dt><dd>{(bot()!.hive_role_assignments ?? []).join(', ') || 'None'}</dd></div>
              </dl>
            </void-description-list>
            <void-actions>
              <void-button variant="outline" onClick={handleRotate}>Rotate Key</void-button>
              <void-button variant="outline" color="error" onClick={() => setDeleteOpen(true)}>Delete Bot</void-button>
            </void-actions>
          </Show>
        </Show>
      </Show>

      <BotCreateDialog
        open={createOpen()}
        onSubmit={handleCreateBot}
        onClose={() => setCreateOpen(false)}
      />

      <void-dialog open={deleteOpen() || undefined} size="sm" ref={listen('void-close', () => setDeleteOpen(false))}>
        <void-dialog-title>Delete Bot</void-dialog-title>
        <void-dialog-description>
          Remove the bot from this project? Its scoped API key will no longer authenticate.
        </void-dialog-description>
        <void-dialog-actions>
          <void-button variant="ghost" onClick={() => setDeleteOpen(false)}>Cancel</void-button>
          <void-button variant="filled" color="error" onClick={handleDelete}>Delete</void-button>
        </void-dialog-actions>
      </void-dialog>
    </void-section>
  );
}
