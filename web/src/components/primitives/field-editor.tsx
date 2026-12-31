// SPDX-License-Identifier: Apache-2.0
// Generic dynamic field editor for a free-form JSON object. Keys with a
// hint get a typed control; any other key gets a control inferred from its
// value, with a raw-JSON fallback. Keys can be added and removed.
// Domain-agnostic: suitable for upstreaming to @voidable/ui.
import { createMemo, createSignal, For, Match, Show, Switch } from 'solid-js';
import { emptyValueFor, fieldText, jsonEqual, kindForField, parseFieldText, type FieldKind } from '../../lib/fields';
import { FIELD_HINT_TYPES, type FieldHint } from '../../lib/ui-config';
import { eventChecked, eventValue, listen } from '../../lib/events';

export interface FieldEditorProps {
  value: Record<string, unknown>;
  hints?: FieldHint[];
  onChange: (next: Record<string, unknown>) => void;
  disabled?: boolean;
  /** Reports whether any control currently holds unparseable text. */
  onValidityChange?: (valid: boolean) => void;
}

const KIND_LABELS: Record<FieldKind, string> = {
  string: 'Text',
  string_list: 'List',
  enum: 'Choice',
  boolean: 'Yes/No',
  number: 'Number',
  markdown: 'Long text',
  json: 'JSON',
};

const ADDABLE_KINDS: FieldKind[] = [...FIELD_HINT_TYPES.filter((k) => k !== 'enum'), 'json'];

export function FieldEditor(props: FieldEditorProps) {
  const [newKey, setNewKey] = createSignal('');
  const [newKind, setNewKind] = createSignal<FieldKind>('string');
  const [addError, setAddError] = createSignal('');
  const [invalid, setInvalid] = createSignal<Record<string, boolean>>({});

  const keys = createMemo(() => {
    const hinted = (props.hints ?? []).map((h) => h.key);
    const adhoc = Object.keys(props.value).filter((k) => !hinted.includes(k)).sort();
    return [...hinted, ...adhoc];
  });

  const hintFor = (key: string) => props.hints?.find((h) => h.key === key);

  function set(key: string, v: unknown) {
    props.onChange({ ...props.value, [key]: v });
  }

  function remove(key: string) {
    const next = { ...props.value };
    delete next[key];
    markValid(key, true);
    props.onChange(next);
  }

  function markValid(key: string, ok: boolean) {
    const next = { ...invalid() };
    if (ok) delete next[key];
    else next[key] = true;
    setInvalid(next);
    props.onValidityChange?.(Object.keys(next).length === 0);
  }

  function add() {
    const key = newKey().trim();
    if (!key) {
      setAddError('Enter a field name');
      return;
    }
    if (key in props.value) {
      setAddError(`"${key}" already exists`);
      return;
    }
    setAddError('');
    setNewKey('');
    set(key, emptyValueFor(newKind()));
  }

  return (
    <void-stack gap="stack">
      <Show when={keys().length === 0}>
        <span data-void-type="caption">No fields</span>
      </Show>
      <For each={keys()}>
        {(key) => {
          const hint = () => hintFor(key);
          const present = () => key in props.value;
          const kind = () => kindForField(key, props.value[key], props.hints);
          return (
            <void-stack gap="tight" data-field={key}>
              <FieldControl
                label={hint()?.label ?? key}
                helper={hint()?.description ?? (hint() ? undefined : KIND_LABELS[kind()])}
                kind={kind()}
                hint={hint()}
                value={props.value[key]}
                disabled={props.disabled}
                onValue={(v) => set(key, v)}
                onValidity={(ok) => markValid(key, ok)}
              />
              <Show when={present()}>
                <void-actions justify="end">
                  <void-button
                    variant="outline"
                    size="sm"
                    color="error"
                    data-action="remove-field"
                    aria-label={`Remove ${key}`}
                    disabled={props.disabled}
                    onClick={() => remove(key)}
                  >
                    Remove
                  </void-button>
                </void-actions>
              </Show>
            </void-stack>
          );
        }}
      </For>
      <void-stack gap="tight">
        <void-split>
          <void-field label="New field name" error={addError() || undefined}>
            <void-input
              placeholder="new_field"
              value={newKey()}
              disabled={props.disabled}
              ref={listen('void-input', (e: Event) => setNewKey(eventValue(e)))}
              onKeyDown={(e: KeyboardEvent) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  add();
                }
              }}
            ></void-input>
          </void-field>
          <void-field label="New field type">
            <void-select>
              <select
                value={newKind()}
                disabled={props.disabled}
                onChange={(e: Event) => setNewKind((e.target as HTMLSelectElement).value as FieldKind)}
              >
                <For each={ADDABLE_KINDS}>{(k) => <option value={k}>{KIND_LABELS[k]}</option>}</For>
              </select>
            </void-select>
          </void-field>
        </void-split>
        <void-actions>
          <void-button size="sm" variant="outline" data-action="add-field" disabled={props.disabled} onClick={add}>
            Add field
          </void-button>
        </void-actions>
      </void-stack>
    </void-stack>
  );
}

interface FieldControlProps {
  label: string;
  helper?: string;
  kind: FieldKind;
  hint?: FieldHint;
  value: unknown;
  disabled?: boolean;
  onValue: (v: unknown) => void;
  onValidity: (ok: boolean) => void;
}

/**
 * A single typed control in its `<void-field>`. Number and JSON controls keep
 * a text draft and only commit parseable values.
 */
function FieldControl(props: FieldControlProps) {
  const [draft, setDraft] = createSignal<string | null>(null);
  const [error, setError] = createSignal('');
  // Keep the raw draft while it still describes the current value (so
  // trailing newlines/partial input survive); drop it once the value
  // changes from outside (e.g. after a reload).
  const text = () => {
    const d = draft();
    if (d === null) return fieldText(props.kind, props.value);
    const parsed = parseFieldText(props.kind, d);
    if (!parsed.ok || jsonEqual(parsed.value, props.value)) return d;
    return fieldText(props.kind, props.value);
  };

  function commitText(raw: string) {
    const res = parseFieldText(props.kind, raw);
    setDraft(raw);
    if (res.ok) {
      setError('');
      props.onValidity(true);
      props.onValue(res.value);
    } else {
      setError(res.error);
      props.onValidity(false);
    }
  }

  const onText = listen('void-input', (e: Event) => commitText(eventValue(e)));

  return (
    <void-field label={props.label} error={error() || undefined}>
      <Switch>
        <Match when={props.kind === 'boolean'}>
          <void-checkbox
            checked={props.value === true}
            disabled={props.disabled}
            ref={listen('void-change', (e: Event) => props.onValue(eventChecked(e)))}
          ></void-checkbox>
        </Match>
        <Match when={props.kind === 'enum'}>
          <void-select>
            <select
              value={typeof props.value === 'string' ? props.value : ''}
              disabled={props.disabled}
              onChange={(e: Event) => props.onValue((e.target as HTMLSelectElement).value)}
            >
              <option value="">Not set</option>
              <For each={props.hint?.options ?? []}>{(o) => <option value={o}>{o}</option>}</For>
            </select>
          </void-select>
        </Match>
        <Match when={props.kind === 'number'}>
          <void-input type="number" value={text()} disabled={props.disabled} ref={onText}></void-input>
        </Match>
        <Match when={props.kind === 'string_list'}>
          <void-textarea
            rows={3}
            autosize
            placeholder="One entry per line"
            value={text()}
            disabled={props.disabled}
            ref={onText}
          ></void-textarea>
        </Match>
        <Match when={props.kind === 'markdown'}>
          <void-textarea rows={5} autosize value={text()} disabled={props.disabled} ref={onText}></void-textarea>
        </Match>
        <Match when={props.kind === 'json'}>
          <void-textarea
            rows={3}
            autosize
            data-kind="json"
            spellcheck="false"
            value={text()}
            disabled={props.disabled}
            ref={onText}
          ></void-textarea>
        </Match>
        <Match when={true}>
          <void-input value={text()} disabled={props.disabled} ref={onText}></void-input>
        </Match>
      </Switch>
      <Show when={props.helper}>
        <void-field-helper>{props.helper}</void-field-helper>
      </Show>
    </void-field>
  );
}
