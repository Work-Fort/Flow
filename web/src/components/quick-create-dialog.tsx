// SPDX-License-Identifier: Apache-2.0
import { createSignal, For, Show } from 'solid-js';
import { FieldEditor } from './primitives/field-editor';
import { AssigneePicker, usePrincipals } from './assignee-picker';
import { useBusy } from '../lib/busy';
import { parseTags } from '../lib/tags';
import type { FieldHint } from '../lib/ui-config';
import { milestoneLabel, type Milestone } from '../stores/milestones';
import { priorityName } from '../lib/item-columns';
import { PRIORITIES, type Bucket, type CreateWorkItemBody, type Priority } from '../stores/work-items';
import { eventChecked, eventValue, listen } from '../lib/events';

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
  const [tags, setTags] = createSignal('');
  const [assignee, setAssignee] = createSignal('');
  const principals = usePrincipals();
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
    setTags('');
    setAssignee('');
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
      const tagList = parseTags(tags());
      const bucket: Bucket = icebox() ? 'icebox' : 'backlog';
      const mid = icebox() ? '' : milestoneId();
      const before = placeTop() ? props.firstItemOf?.(mid, bucket) : undefined;
      await props.onSubmit({
        title: title().trim(),
        description: description().trim() || undefined,
        priority: priority(),
        tags: tagList.length > 0 ? tagList : undefined,
        assigned_agent_id: assignee() || undefined,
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
      <void-dialog-title>New item{props.instanceName ? `: ${props.instanceName}` : ''}</void-dialog-title>
      <void-dialog-body>
        <Show when={props.open}>
          <form onSubmit={submit}>
            <void-stack gap="stack">
              <void-field label="Title" required>
                <void-input
                  name="title"
                  required
                  autofocus
                  placeholder="Short summary"
                  value={title()}
                  ref={listen('void-input', (e: Event) => setTitle(eventValue(e)))}
                ></void-input>
              </void-field>
              <void-field label="Description">
                <void-textarea
                  name="description"
                  rows={4}
                  autosize
                  value={description()}
                  ref={listen('void-input', (e: Event) => setDescription(eventValue(e)))}
                ></void-textarea>
              </void-field>
              <void-field label="Priority">
                <void-select>
                  <select
                    name="priority"
                    value={priority()}
                    onChange={(e: Event) => setPriority((e.target as HTMLSelectElement).value as Priority)}
                  >
                    <For each={PRIORITIES}>{(p) => <option value={p}>{priorityName(p)}</option>}</For>
                  </select>
                </void-select>
              </void-field>
              <void-field label="Tags">
                <void-input
                  name="tags"
                  value={tags()}
                  ref={listen('void-input', (e: Event) => setTags(eventValue(e)))}
                ></void-input>
                <void-field-helper>Up to 10, separated by commas: letters, digits and hyphens</void-field-helper>
              </void-field>
              <void-field label="Assignee">
                <AssigneePicker value={assignee()} directory={principals()} onChange={setAssignee} />
              </void-field>
              <void-stack gap="inside" role="group" aria-label="Planning">
                <void-split>
                  <void-field label="Milestone">
                    <void-select>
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
                    </void-select>
                  </void-field>
                  <void-field label="Rank">
                    <void-select>
                      <select
                        name="placement"
                        value={placeTop() ? 'top' : 'bottom'}
                        onChange={(e: Event) => setPlaceTop((e.target as HTMLSelectElement).value === 'top')}
                      >
                        <option value="bottom">Bottom of group</option>
                        <option value="top">Top of group</option>
                      </select>
                    </void-select>
                  </void-field>
                </void-split>
                <void-checkbox
                  name="icebox"
                  checked={icebox()}
                  ref={listen('void-change', (e: Event) => setIcebox(eventChecked(e)))}
                >
                  Icebox (park it; it can't be started until un-iceboxed)
                </void-checkbox>
              </void-stack>
              <void-collapsible>
                <void-collapsible-trigger>Fields</void-collapsible-trigger>
                <void-collapsible-content>
                  <FieldEditor value={fields()} hints={props.hints} onChange={setFields} onValidityChange={setFieldsValid} />
                </void-collapsible-content>
              </void-collapsible>
              <Show when={error()}>
                <void-banner color="error">
                  <void-banner-description>{error()}</void-banner-description>
                </void-banner>
              </Show>
            </void-stack>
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
