// SPDX-License-Identifier: Apache-2.0
// Untrusted Markdown (descriptions, fields, comments) as elements in a
// <void-prose>. Built from the parsed tree, never from an HTML string.
import { createMemo } from 'solid-js';
import { Dynamic, type JSX } from '@solidjs/web';
import { parseMarkdown, safeLink, type Block, type Inline, type ListItem } from '../lib/markdown';
import { MentionChip } from './mention-chip';

/** Above this, text is shown as written: rendering it would stall the page. */
const MAX_LENGTH = 200_000;

/** Running text keeps a readable line (about 80 characters); tables and code use the whole width. */
const READING = { 'max-inline-size': 'var(--void-measure)' } as const;

interface Props {
  text: string;
  /** Tighter spacing, for comments and the drawer. */
  compact?: boolean;
  /** Renders runs of plain text (e.g. with seekable timestamps). */
  renderText?: (text: string) => JSX.Element;
}

/** A link of untrusted text; other sites open in a new tab without a referrer. */
function Anchor(props: { href: string; external: boolean; children: JSX.Element }) {
  return (
    <a href={props.href} target={props.external ? '_blank' : undefined} rel={props.external ? 'noopener noreferrer' : undefined}>
      {props.children}
    </a>
  );
}

/** The state of a checklist entry. It cannot be ticked here, so it is a mark and not a control. */
function TaskMark(props: { done: boolean }) {
  return (
    <svg
      role="img"
      aria-label={props.done ? 'Done' : 'Not done'}
      data-task={props.done ? 'done' : 'open'}
      viewBox="0 0 16 16"
      width="1em"
      height="1em"
      fill="none"
      stroke="currentColor"
      stroke-width="1.75"
      stroke-linecap="round"
      stroke-linejoin="round"
      style={{ color: props.done ? 'var(--void-color-success)' : 'var(--void-color-text-muted)', position: 'absolute', 'inset-inline-start': '0', 'inset-block-start': '0.25em' }}
    >
      {props.done ? <path d="M3 8.5l3.5 3.5L13 4.5" /> : <circle cx="8" cy="8" r="5.5" />}
    </svg>
  );
}

/** Plain text in which only http(s) URLs become links. */
export function LinkedText(props: { text: string }) {
  const parts = createMemo(() => props.text.split(/(https?:\/\/[^\s<>"'`]*[^\s<>"'`?!.,:;)\]])/i));
  return (
    <>
      {parts().map((p) => {
        const link = /^https?:\/\//i.test(p) ? safeLink(p) : null;
        return link ? <Anchor href={link.href} external={link.external}>{p}</Anchor> : p;
      })}
    </>
  );
}

export function Markdown(props: Props) {
  const blocks = createMemo(() => (props.text.length > MAX_LENGTH ? null : parseMarkdown(props.text)));
  // The renderer of plain text is fixed for the component's life; what it reads may change.
  const plain = (v: string): JSX.Element => (props.renderText ? props.renderText(v) : v);

  function inline(nodes: Inline[]): JSX.Element {
    return nodes.map((n): JSX.Element => {
      switch (n.t) {
        case 'text':
          return plain(n.v);
        case 'br':
          return <br />;
        case 'code':
          return <code>{n.v}</code>;
        case 'mention':
          return <MentionChip name={n.name} />;
        case 'em':
          return <em>{inline(n.c)}</em>;
        case 'strong':
          return <strong>{inline(n.c)}</strong>;
        case 'del':
          return <del>{inline(n.c)}</del>;
        case 'link':
          return <Anchor href={n.href} external={n.external}>{inline(n.c)}</Anchor>;
      }
    });
  }

  function listItem(it: ListItem, tight: boolean): JSX.Element {
    return (
      <li style={it.checked === undefined ? undefined : { 'list-style': 'none', position: 'relative', 'padding-inline-start': '1.625em' }}>
        {it.checked === undefined ? null : <TaskMark done={it.checked} />}
        {it.c.map((b, i) => (b.t === 'p' && (tight || (it.checked !== undefined && i === 0)) ? inline(b.c) : block(b)))}
      </li>
    );
  }

  /** `top`: not inside a list or quote, which already limit their content. */
  function block(b: Block, top = false): JSX.Element {
    const reading = top ? READING : undefined;
    switch (b.t) {
      case 'p':
        return <p style={reading}>{inline(b.c)}</p>;
      case 'heading':
        // The page's own title is the only <h1>.
        return <Dynamic component={`h${Math.min(6, b.level + 1)}` as 'h2'}>{inline(b.c)}</Dynamic>;
      case 'code':
        return (
          <pre tabindex="0" data-lang={b.lang || undefined}>
            <code>{b.v}</code>
          </pre>
        );
      case 'quote':
        return <blockquote style={reading}>{b.c.map((c) => block(c))}</blockquote>;
      case 'list': {
        const items = b.items.map((it) => listItem(it, b.tight));
        if (b.ordered) return <ol style={reading} start={b.start === 1 ? undefined : b.start}>{items}</ol>;
        // A checklist without other entries needs no room for bullets.
        const checklist = b.items.every((it) => it.checked !== undefined);
        return <ul style={checklist ? { ...reading, 'padding-inline-start': '0' } : reading}>{items}</ul>;
      }
      case 'table':
        return (
          <void-table scrollable compact aria-label="Table">
            <table>
              <thead>
                <tr>{b.head.map((c, i) => <th style={{ 'text-align': b.align[i] }}>{inline(c)}</th>)}</tr>
              </thead>
              <tbody>
                {b.rows.map((r) => <tr>{r.map((c, i) => <td style={{ 'text-align': b.align[i] }}>{inline(c)}</td>)}</tr>)}
              </tbody>
            </table>
          </void-table>
        );
      case 'hr':
        return <hr />;
    }
  }

  return (
    <>
      {blocks() ? (
        <void-prose width="full" compact={props.compact || undefined} data-markdown="">
          {blocks()!.map((b) => block(b, true))}
        </void-prose>
      ) : (
        <void-prose preserve compact={props.compact || undefined} data-markdown="plain">
          {props.text}
        </void-prose>
      )}
    </>
  );
}
