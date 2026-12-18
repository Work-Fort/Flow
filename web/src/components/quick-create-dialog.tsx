// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { FieldEditor } from './primitives/field-editor';
import { useBusy } from '../lib/busy';
import type { FieldHint } from '../lib/ui-config';
import { milestoneLabel, type Milestone } from '../stores/milestones';
import { PRIORITIES, type Bucket, type CreateWorkItemBody, type Priority } from '../stores/work-items';
import { listen } from '../lib/events';

interface Props {
  open: boolean;
  instanceName?: string;
  hints?: FieldHint[];
  /** Milestones accepting this instance's items (completed ones are hidden). */
  milestones?: Milestone[];
  /** First item of a ranking group, for "top of group" placement. */
  firstItemOf?: (milestoneId: string, bucket: Bucket) => string | undefined;
  onSubmit: (body: CreateWorkItemBody) => Promise<void>;
  onClose: () => void;
}

/** Quick issue / work item creation (#flow#4626). */
export function QuickCreateDialog(props: Props) {
  const [title, setTitle] = createSignal('');
  const [description, setDescription] = createSignal('');
  const [priority, setPriority] = createSignal<Priority>('normal');
  const [fields, setFields] = createSignal<Record<string, unknown>>({});
  const [milestoneId, setMilestoneId] = createSignal('');
  const [icebox, setIcebox] = createSignal(false);
  const [placeTop, setPlaceTop] = createSignal(false);
  const openMilestones = () => (props.milestones ?? []).filter((m) => m.status !== 'completed');
  const [fieldsValid, setFieldsValid] = createSignal(true);
  const [submitting, setSubmitting] = createSignal(false);
  const [error, setError] = createSignal('');

  useBusy(() => props.open);

  function reset() {
    setTitle('');
    setDescription('');
    setPriority('normal');
    setFields({});
    setMilestoneId('');
    setIcebox(false);
    setPlaceTop(false);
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
      const bucket: Bucket = icebox() ? 'icebox' : 'backlog';
      const mid = icebox() ? '' : milestoneId();
      const before = placeTop() ? props.firstItemOf?.(mid, bucket) : undefined;
      await props.onSubmit({
        title: title().trim(),
        description: description().trim() || undefined,
        priority: priority(),
        fields: Object.keys(f).length > 0 ? f : undefined,
        milestone_id: mid || undefined,
        bucket: icebox() ? 'icebox' : undefined,
        before_item_id: before,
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
            <div class="flow-form-row" role="group" aria-label="Planning">
              <label class="flow-form-label">
                Milestone
                <select
                  name="milestone_id"
                  value={milestoneId()}
                  disabled={icebox()}
                  onChange={(e: Event) => setMilestoneId((e.target as HTMLSelectElement).value)}
                >
                  <option value="">Unassigned</option>
                  <For each={openMilestones()}>
                    {(m) => (
                      <option value={m.id} selected={m.id === milestoneId()}>
                        {milestoneLabel(m)}{m.status === 'planned' ? ' (planned)' : ''} · {m.scope_type}
                      </option>
                    )}
                  </For>
                </select>
              </label>
              <label class="flow-form-label">
                Rank
                <select
                  name="placement"
                  value={placeTop() ? 'top' : 'bottom'}
                  onChange={(e: Event) => setPlaceTop((e.target as HTMLSelectElement).value === 'top')}
                >
                  <option value="bottom">Bottom of group</option>
                  <option value="top">Top of group</option>
                </select>
              </label>
              <label class="flow-check">
                <input
                  type="checkbox"
                  name="icebox"
                  checked={icebox()}
                  onChange={(e: Event) => setIcebox((e.target as HTMLInputElement).checked)}
                />
                Icebox (park it; it can't be started until un-iceboxed)
              </label>
            </div>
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
