// SPDX-License-Identifier: Apache-2.0
import { createSignal, For } from 'solid-js';
import { useBusy } from '../lib/busy';
import type { CreateProjectBody } from '../stores/projects';
import type { Vocabulary } from '../stores/vocabularies';
import { listen } from '../lib/events';

interface Props {
  open: boolean;
  vocabularies: Vocabulary[];
  onSubmit: (body: CreateProjectBody) => Promise<void>;
  onClose: () => void;
}

const RETENTION_OPTIONS = [
  { label: 'Permanent', value: '' },
  { label: '30 days', value: '30' },
  { label: '90 days', value: '90' },
  { label: '180 days', value: '180' },
  { label: '365 days', value: '365' },
];

export function ProjectCreateDialog(props: Props) {
  const [name, setName] = createSignal('');
  const [description, setDescription] = createSignal('');
  const [channelName, setChannelName] = createSignal('');
  const [vocabularyId, setVocabularyId] = createSignal('');
  const [retentionDays, setRetentionDays] = createSignal('');
  const [channelAlreadyExists, setChannelAlreadyExists] = createSignal(false);
  const [submitting, setSubmitting] = createSignal(false);

  useBusy(() => props.open);

  function inputVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLInputElement).value;
  }

  function selectVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLSelectElement).value;
  }

  async function handleSubmit() {
    if (!name().trim()) return;
    setSubmitting(true);
    try {
      const body: CreateProjectBody = {
        name: name().trim(),
        description: description().trim() || undefined,
        channel_name: channelName().trim() || undefined,
        vocabulary_id: vocabularyId() || undefined,
        retention_days: retentionDays() ? parseInt(retentionDays(), 10) : null,
        channel_already_exists: channelAlreadyExists() || undefined,
      };
      await props.onSubmit(body);
      setName('');
      setDescription('');
      setChannelName('');
      setVocabularyId('');
      setRetentionDays('');
      setChannelAlreadyExists(false);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <void-dialog open={props.open || undefined} ref={listen('void-close', props.onClose)}>
      <void-dialog-title>Create Project</void-dialog-title>
      <void-dialog-body>
        <void-stack gap="inside">
          <void-field label="Project name" required>
            <void-input
              placeholder="Project name"
              value={name()}
              required
              ref={listen('void-input', (e: Event) => setName(inputVal(e)))}
              onInput={(e: Event) => setName(inputVal(e))}
            />
          </void-field>
          <void-field label="Description">
            <void-input
              placeholder="Description"
              value={description()}
              ref={listen('void-input', (e: Event) => setDescription(inputVal(e)))}
              onInput={(e: Event) => setDescription(inputVal(e))}
            />
          </void-field>
          <void-field label="Sharkfin channel">
            <void-input
              placeholder="#flow"
              value={channelName()}
              ref={listen('void-input', (e: Event) => setChannelName(inputVal(e)))}
              onInput={(e: Event) => setChannelName(inputVal(e))}
            />
          </void-field>
          <void-field label="Vocabulary">
            <void-select value={vocabularyId()} ref={listen('void-change', (e: Event) => setVocabularyId(selectVal(e)))}>
              <select value={vocabularyId()} onChange={(e: Event) => setVocabularyId(selectVal(e))}>
                <option value="">Default (SDLC)</option>
                <For each={props.vocabularies}>
                  {(v) => <option value={v.id}>{v.name}</option>}
                </For>
              </select>
            </void-select>
          </void-field>
          <void-field label="Audit retention">
            <void-select value={retentionDays()} ref={listen('void-change', (e: Event) => setRetentionDays(selectVal(e)))}>
              <select value={retentionDays()} onChange={(e: Event) => setRetentionDays(selectVal(e))}>
                <For each={RETENTION_OPTIONS}>
                  {(o) => <option value={o.value}>{o.label}</option>}
                </For>
              </select>
            </void-select>
          </void-field>
          <details>
            <summary class="flow-muted" style="cursor: pointer;">Advanced</summary>
            <label style="display: flex; align-items: center; gap: 0.5rem; margin-top: 0.5rem;">
              <input
                type="checkbox"
                checked={channelAlreadyExists()}
                onChange={(e: Event) => setChannelAlreadyExists((e.target as HTMLInputElement).checked)}
              />
              Channel already exists in Sharkfin
            </label>
          </details>
        </void-stack>
      </void-dialog-body>
      <void-dialog-actions>
        <void-button variant="ghost" onClick={props.onClose}>Cancel</void-button>
        <void-button variant="filled" onClick={handleSubmit} disabled={submitting() || !name().trim()}>
          {submitting() ? 'Creating…' : 'Create'}
        </void-button>
      </void-dialog-actions>
    </void-dialog>
  );
}
