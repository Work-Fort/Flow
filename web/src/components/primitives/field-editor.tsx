// SPDX-License-Identifier: Apache-2.0
// Generic dynamic field editor for a free-form JSON object. Keys with a
// hint get a typed control; any other key gets a control inferred from its
// value, with a raw-JSON fallback. Keys can be added and removed.
// Domain-agnostic: suitable for upstreaming to @voidable/ui.
import { createMemo, createSignal, For, Match, Show, Switch } from 'solid-js';
import { emptyValueFor, fieldText, jsonEqual, kindForField, parseFieldText, type FieldKind } from '../../lib/fields';
import { FIELD_HINT_TYPES, type FieldHint } from '../../lib/ui-config';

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
    <div class="field-editor">
      <Show when={keys().length === 0}>
        <p class="field-editor-empty">No fields</p>
      </Show>
      <For each={keys()}>
        {(key) => {
          const hint = () => hintFor(key);
          const present = () => key in props.value;
          const kind = () => kindForField(key, props.value[key], props.hints);
          return (
            <div class="field-editor-row" data-field={key}>
              <label class="field-editor-label" for={`fe-${key}`}>
                {hint()?.label ?? key}
                <Show when={!hint()}>
                  <span class="field-editor-kind">{KIND_LABELS[kind()]}</span>
                </Show>
              </label>
              <div class="field-editor-control">
                <FieldControl
                  id={`fe-${key}`}
                  kind={kind()}
                  hint={hint()}
                  value={props.value[key]}
                  disabled={props.disabled}
                  onValue={(v) => set(key, v)}
                  onValidity={(ok) => markValid(key, ok)}
                />
                <Show when={hint()?.description}>
                  <span class="field-editor-help">{hint()!.description}</span>
                </Show>
              </div>
              <Show when={present()}>
                <button
                  type="button"
                  class="field-editor-remove"
                  aria-label={`Remove ${key}`}
                  disabled={props.disabled}
                  on:click={() => remove(key)}
                >
                  ×
                </button>
              </Show>
            </div>
          );
        }}
      </For>
      <div class="field-editor-add">
        <input
          type="text"
          aria-label="New field name"
          placeholder="new_field"
          value={newKey()}
          disabled={props.disabled}
          on:input={(e: Event) => setNewKey((e.target as HTMLInputElement).value)}
          on:keydown={(e: KeyboardEvent) => {
            if (e.key === 'Enter') {
              e.preventDefault();
              add();
            }
          }}
        />
        <select
          aria-label="New field type"
          value={newKind()}
          disabled={props.disabled}
          on:change={(e: Event) => setNewKind((e.target as HTMLSelectElement).value as FieldKind)}
        >
          <For each={ADDABLE_KINDS}>{(k) => <option value={k}>{KIND_LABELS[k]}</option>}</For>
        </select>
        <void-button size="sm" variant="outline" disabled={props.disabled} on:click={add}>
          Add field
        </void-button>
        <Show when={addError()}>
          <span class="field-editor-error" role="alert">{addError()}</span>
        </Show>
      </div>
    </div>
  );
}

interface FieldControlProps {
  id: string;
  kind: FieldKind;
  hint?: FieldHint;
  value: unknown;
  disabled?: boolean;
  onValue: (v: unknown) => void;
  onValidity: (ok: boolean) => void;
}

/** A single typed control. Number and JSON controls keep a text draft and only commit parseable values. */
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

  const inputVal = (e: Event) => (e.target as HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement).value;

  return (
    <>
      <Switch>
        <Match when={props.kind === 'boolean'}>
          <input
            id={props.id}
            type="checkbox"
            checked={props.value === true}
            disabled={props.disabled}
            on:change={(e: Event) => props.onValue((e.target as HTMLInputElement).checked)}
          />
        </Match>
        <Match when={props.kind === 'enum'}>
          <select
            id={props.id}
            value={typeof props.value === 'string' ? props.value : ''}
            disabled={props.disabled}
            on:change={(e: Event) => props.onValue(inputVal(e))}
          >
            <option value="">—</option>
            <For each={props.hint?.options ?? []}>{(o) => <option value={o}>{o}</option>}</For>
          </select>
        </Match>
        <Match when={props.kind === 'number'}>
          <input
            id={props.id}
            type="number"
            value={text()}
            disabled={props.disabled}
            on:input={(e: Event) => commitText(inputVal(e))}
          />
        </Match>
        <Match when={props.kind === 'string_list'}>
          <textarea
            id={props.id}
            rows={3}
            placeholder="One entry per line"
            value={text()}
            disabled={props.disabled}
            on:input={(e: Event) => commitText(inputVal(e))}
          />
        </Match>
        <Match when={props.kind === 'markdown'}>
          <textarea
            id={props.id}
            rows={5}
            value={text()}
            disabled={props.disabled}
            on:input={(e: Event) => commitText(inputVal(e))}
          />
        </Match>
        <Match when={props.kind === 'json'}>
          <textarea
            id={props.id}
            rows={3}
            class="field-editor-json"
            value={text()}
            disabled={props.disabled}
            on:input={(e: Event) => commitText(inputVal(e))}
          />
        </Match>
        <Match when={true}>
          <input
            id={props.id}
            type="text"
            value={text()}
            disabled={props.disabled}
            on:input={(e: Event) => commitText(inputVal(e))}
          />
        </Match>
      </Switch>
      <Show when={error()}>
        <span class="field-editor-error" role="alert">{error()}</span>
      </Show>
    </>
  );
}
