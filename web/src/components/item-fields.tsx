// SPDX-License-Identifier: Apache-2.0
// Read-only view of a work item's free-form `fields`: labels from
// `field_hints`, long text as Markdown, lists and objects as lists. Values
// are untrusted text.
import { createMemo, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { LinkedText, Markdown } from './markdown';
import { actionLinks } from '../lib/action-urls';
import { formatDateTime } from '../lib/datetime';
import { isEmptyValue, isLongText } from '../lib/fields';
import { columnLabel } from '../lib/item-columns';
import type { FieldHint } from '../lib/ui-config';
import { assigneeLabel, type PrincipalDirectory } from '../stores/principals';

const TIMESTAMP = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$/;
/** Deeper values than this are shown as indented JSON. */
const MAX_DEPTH = 4;

interface Props {
  fields: Record<string, unknown> | null | undefined;
  hints?: FieldHint[];
  directory: PrincipalDirectory | undefined;
  /** One-line values (for a side column) or the ones that need the full width. */
  part: 'short' | 'long';
  /** The caller writes the heading. */
  bare?: boolean;
}

interface Entry {
  key: string;
  label: string;
  value: unknown;
  /** Needs the full width: long text, lists and objects. */
  wide: boolean;
}

function scalar(v: unknown): JSX.Element {
  if (typeof v === 'boolean') return v ? 'Yes' : 'No';
  if (typeof v !== 'string') return String(v);
  if (TIMESTAMP.test(v)) return <time datetime={v} title={v}>{formatDateTime(v)}</time>;
  return <LinkedText text={v} />;
}

function nested(v: unknown, depth: number): JSX.Element {
  if (typeof v === 'string' && isLongText(v)) return <Markdown text={v} compact />;
  if (typeof v !== 'object' || v === null) return scalar(v);
  if (depth >= MAX_DEPTH) return <pre tabindex="0"><code>{JSON.stringify(v, null, 2)}</code></pre>;
  if (Array.isArray(v)) return <ul>{v.filter((x) => !isEmptyValue(x)).map((x) => <li>{nested(x, depth + 1)}</li>)}</ul>;
  const parts = Object.entries(v).filter(([, x]) => !isEmptyValue(x));
  // A small record in a list reads best on one line.
  if (depth > 0 && parts.every(([, x]) => typeof x !== 'object' && !(typeof x === 'string' && isLongText(x)))) {
    return parts.map(([k, x], i) => <>{i > 0 ? ', ' : ''}{k}: {scalar(x)}</>);
  }
  return (
    <ul>
      {parts.map(([k, x]) => <li><strong>{k}</strong>: {nested(x, depth + 1)}</li>)}
    </ul>
  );
}

/** A value that needs the full width: text as Markdown, lists and objects as lists. */
export function WideValue(props: { name: string; value: unknown }) {
  const links = () => (props.name === 'action_urls' ? actionLinks({ action_urls: props.value }) : []);
  return (
    <Show when={typeof props.value !== 'string'} fallback={<Markdown text={props.value as string} />}>
      <void-prose compact width="full">
        {links().length > 0 && links().length === (props.value as unknown[]).length ? (
          <ul>{links().map((l) => <li><a href={l.url} target="_blank" rel="noopener noreferrer">{l.label}</a></li>)}</ul>
        ) : (
          nested(props.value, 0)
        )}
      </void-prose>
    </Show>
  );
}

export function ItemFields(props: Props) {
  const entries = createMemo((): Entry[] => {
    const fields = props.fields ?? {};
    const hints = props.hints ?? [];
    const hinted = hints.map((h) => h.key);
    const keys = [...new Set(hinted), ...Object.keys(fields).filter((k) => !hinted.includes(k)).sort()];
    return keys
      .filter((k) => !isEmptyValue(fields[k]))
      .map((key) => {
        const value = fields[key];
        const hint = hints.find((h) => h.key === key);
        const wide = typeof value === 'object' || (typeof value === 'string' && (hint?.type === 'markdown' || isLongText(value)));
        return { key, label: hint?.label || columnLabel(key), value, wide };
      });
  });
  const shown = createMemo(() => entries().filter((e) => e.wide === (props.part === 'long')));

  /** A person or agent by name: the requester, and any value that is a principal ID. */
  const person = (e: Entry): string | null => {
    if (typeof e.value !== 'string') return null;
    const list = props.directory?.principals;
    return e.key === 'requester' || list?.some((p) => p.principal === e.value) ? assigneeLabel(list, e.value) : null;
  };

  return (
    <Show when={shown().length > 0}>
      <void-section aria-label="Fields" data-testid="item-fields">
        <Show when={!props.bare}>
          <void-section-head>
            <h2>Fields</h2>
          </void-section-head>
        </Show>
        <Show when={props.part === 'short'}>
          <void-description-list justify="start" style={{ '--void-description-list-label-width': '8rem' }}>
            <dl>
              <For each={shown()}>
                {(e) => (
                  <div data-read-field={e.key}>
                    <dt>{e.label}</dt>
                    <dd style={{ 'overflow-wrap': 'anywhere' }}>{person(e) ?? scalar(e.value)}</dd>
                  </div>
                )}
              </For>
            </dl>
          </void-description-list>
        </Show>
        <Show when={props.part === 'long'}>
          <void-description-list layout="grid" columns="1">
            <dl>
              <For each={shown()}>
                {(e) => (
                  <div data-read-field={e.key}>
                    <dt>{e.label}</dt>
                    <dd style={{ 'overflow-wrap': 'anywhere' }}><WideValue name={e.key} value={e.value} /></dd>
                  </div>
                )}
              </For>
            </dl>
          </void-description-list>
        </Show>
      </void-section>
    </Show>
  );
}
