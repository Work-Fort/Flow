// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { FieldEditor } from './primitives/field-editor';
import { useBusy } from '../lib/busy';
import type { FieldHint } from '../lib/ui-config';
import { PRIORITIES, type CreateWorkItemBody, type Priority } from '../stores/work-items';
import { listen } from '../lib/events';

interface Props {
  open: boolean;
  instanceName?: string;
  hints?: FieldHint[];
  onSubmit: (body: CreateWorkItemBody) => Promise<void>;
  onClose: () => void;
}

/** Quick issue / work item creation (#flow#4626). */
export function QuickCreateDialog(props: Props) {
  const [title, setTitle] = createSignal('');
  const [description, setDescription] = createSignal('');
  const [priority, setPriority] = createSignal<Priority>('normal');
  const [fields, setFields] = createSignal<Record<string, unknown>>({});
  const [fieldsValid, setFieldsValid] = createSignal(true);
  const [submitting, setSubmitting] = createSignal(false);
  const [error, setError] = createSignal('');

  useBusy(() => props.open);

  function reset() {
    setTitle('');
    setDescription('');
    setPriority('normal');
    setFields({});
    setFieldsValid(true);
    setError('');
  }

  async function submit(e?: Event) {
    e?.preventDefault();
    if (!title().trim() || !fieldsValid() || submitting()) return;
    setSubmitting(true);
    setError('');
    try {
      const f = fields();
      await props.onSubmit({
        title: title().trim(),
        description: description().trim() || undefined,
        priority: priority(),
        fields: Object.keys(f).length > 0 ? f : undefined,
      });
      reset();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSubmitting(false);
    }
  }

  function close() {
    reset();
    props.onClose();
  }

  return (
    <void-dialog open={props.open || undefined} size="lg" aria-label="New work item" ref={listen('void-close', close)}>
      <void-dialog-title>New item{props.instanceName ? ` — ${props.instanceName}` : ''}</void-dialog-title>
      <void-dialog-body>
        <Show when={props.open}>
          <form class="flow-form" onSubmit={submit}>
            <label class="flow-form-label">
              Title
              <input
                type="text"
                name="title"
                required
                autofocus
                placeholder="Short summary"
                value={title()}
                onInput={(e: Event) => setTitle((e.target as HTMLInputElement).value)}
              />
            </label>
            <label class="flow-form-label">
              Description
              <textarea
                name="description"
                rows={4}
                value={description()}
                onInput={(e: Event) => setDescription((e.target as HTMLTextAreaElement).value)}
              />
            </label>
            <label class="flow-form-label">
              Priority
              <select
                name="priority"
                value={priority()}
                onChange={(e: Event) => setPriority((e.target as HTMLSelectElement).value as Priority)}
              >
                <For each={PRIORITIES}>{(p) => <option value={p}>{p}</option>}</For>
              </select>
            </label>
            <details>
              <summary class="flow-muted">Fields</summary>
              <FieldEditor value={fields()} hints={props.hints} onChange={setFields} onValidityChange={setFieldsValid} />
            </details>
            <Show when={error()}>
              <void-banner color="error">
                <void-banner-description>{error()}</void-banner-description>
              </void-banner>
            </Show>
          </form>
        </Show>
      </void-dialog-body>
      <void-dialog-actions>
        <void-button variant="ghost" onClick={close}>Cancel</void-button>
        <void-button
          variant="filled"
          data-action="create-item"
          disabled={submitting() || !title().trim() || !fieldsValid()}
          onClick={() => submit()}
        >
          {submitting() ? 'Creating…' : 'Create'}
        </void-button>
      </void-dialog-actions>
    </void-dialog>
  );
}
