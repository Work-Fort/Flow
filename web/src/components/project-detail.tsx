// SPDX-License-Identifier: Apache-2.0
import { createSignal, Show, untrack } from 'solid-js';
import { flowAPI } from '../client';
import { useBusy } from '../lib/busy';
import type { PatchProjectBody, Project } from '../stores/projects';
import { BotPanel } from './bot-panel';
import { RetentionControls } from './retention-controls';
import { listen } from '../lib/events';

interface Props {
  project: Project;
  onUpdated: (p: Project) => void;
  onDeleted: () => void;
}

const RETENTION_OPTIONS = [
  { label: 'Permanent', value: '' },
  { label: '30 days', value: '30' },
  { label: '90 days', value: '90' },
  { label: '180 days', value: '180' },
  { label: '365 days', value: '365' },
];

export function ProjectDetail(props: Props) {
  const [editing, setEditing] = createSignal(false);
  const [confirmDelete, setConfirmDelete] = createSignal(false);
  // Initial values only; openEdit() reseeds them from the current project.
  const initial = untrack(() => props.project);
  const [name, setName] = createSignal(initial.name);
  const [description, setDescription] = createSignal(initial.description ?? '');
  const [retentionDays, setRetentionDays] = createSignal(
    initial.retention_days != null ? String(initial.retention_days) : ''
  );

  useBusy(editing);

  function openEdit() {
    setName(props.project.name);
    setDescription(props.project.description ?? '');
    setRetentionDays(props.project.retention_days != null ? String(props.project.retention_days) : '');
    setEditing(true);
  }

  async function handleSave() {
    const body: PatchProjectBody = {
      name: name().trim() || undefined,
      description: description().trim() || undefined,
    };
    if (retentionDays()) {
      body.retention_days = parseInt(retentionDays(), 10);
    } else {
      body.clear_retention_days = true;
    }
    const updated = await flowAPI.patch<Project>(`/v1/projects/${props.project.id}`, body);
    setEditing(false);
    props.onUpdated(updated);
  }

  async function handleDelete() {
    await flowAPI.delete(`/v1/projects/${props.project.id}`);
    setConfirmDelete(false);
    props.onDeleted();
  }

  function inputVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLInputElement).value;
  }

  function selectVal(e: Event): string {
    return (e as CustomEvent<{ value?: string }>).detail?.value ?? (e.target as HTMLSelectElement).value;
  }

  return (
    <div>
      <div class="flow-header">
        <h2 style="margin: 0;">{props.project.name}</h2>
        <void-actions>
          <void-button variant="ghost" onClick={openEdit}>Edit</void-button>
          <void-button variant="ghost" color="error" onClick={() => setConfirmDelete(true)}>
            Delete
          </void-button>
        </void-actions>
      </div>

      <Show when={props.project.description}>
        <p class="flow-muted">{props.project.description}</p>
      </Show>

      <dl class="flow-dl">
        <dt>Channel</dt>
        <dd>{props.project.channel_name ?? '—'}</dd>
        <dt>Vocabulary</dt>
        <dd>{props.project.vocabulary_id ?? '—'}</dd>
        <dt>Retention</dt>
        <dd>{props.project.retention_days != null ? `${props.project.retention_days} days` : 'Permanent'}</dd>
      </dl>

      <BotPanel projectId={props.project.id} />

      <RetentionControls
        project={props.project}
        onUpdated={props.onUpdated}
      />

      <void-dialog open={editing() || undefined} ref={listen('void-close', () => setEditing(false))}>
        <void-dialog-title>Edit Project</void-dialog-title>
        <void-dialog-body>
          <void-stack gap="inside">
            <void-field label="Project name">
              <void-input
                placeholder="Project name"
                value={name()}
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
            <void-field label="Audit retention">
              <void-select value={retentionDays()} ref={listen('void-change', (e: Event) => setRetentionDays(selectVal(e)))}>
                <select value={retentionDays()} onChange={(e: Event) => setRetentionDays(selectVal(e))}>
                  {RETENTION_OPTIONS.map((o) => <option value={o.value}>{o.label}</option>)}
                </select>
              </void-select>
            </void-field>
          </void-stack>
        </void-dialog-body>
        <void-dialog-actions>
          <void-button variant="ghost" onClick={() => setEditing(false)}>Cancel</void-button>
          <void-button variant="filled" onClick={handleSave}>Save</void-button>
        </void-dialog-actions>
      </void-dialog>

      <void-dialog open={confirmDelete() || undefined} size="sm" ref={listen('void-close', () => setConfirmDelete(false))}>
        <void-dialog-title>Delete Project</void-dialog-title>
        <void-dialog-description>
          Delete {props.project.name}? This cannot be undone.
        </void-dialog-description>
        <void-dialog-actions>
          <void-button variant="ghost" onClick={() => setConfirmDelete(false)}>Cancel</void-button>
          <void-button variant="filled" color="error" onClick={handleDelete}>Delete</void-button>
        </void-dialog-actions>
      </void-dialog>
    </div>
  );
}
