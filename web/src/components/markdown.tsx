// SPDX-License-Identifier: Apache-2.0
// Untrusted Markdown (descriptions, fields, comments) as elements in a
// <void-prose>. Built from the parsed tree, never from an HTML string.
import { createMemo } from 'solid-js';
import { Dynamic, type JSX } from '@solidjs/web';
import { parseMarkdown, safeLink, type Block, type Inline, type ListItem } from '../lib/markdown';

/** Above this, text is shown as written: rendering it would stall the page. */
const MAX_LENGTH = 200_000;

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
      <li>
        {it.checked === undefined ? null : <input type="checkbox" disabled checked={it.checked} aria-label={it.checked ? 'Done' : 'Not done'} />}
        {it.c.map((b, i) => (b.t === 'p' && (tight || (it.checked !== undefined && i === 0)) ? inline(b.c) : block(b)))}
      </li>
    );
  }

  function block(b: Block): JSX.Element {
    switch (b.t) {
      case 'p':
        return <p>{inline(b.c)}</p>;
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
        return <blockquote>{b.c.map(block)}</blockquote>;
      case 'list': {
        const items = b.items.map((it) => listItem(it, b.tight));
        return b.ordered ? <ol start={b.start === 1 ? undefined : b.start}>{items}</ol> : <ul>{items}</ul>;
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
          {blocks()!.map(block)}
        </void-prose>
      ) : (
        <void-prose width="full" preserve compact={props.compact || undefined} data-markdown="plain">
          {props.text}
        </void-prose>
      )}
    </>
  );
}
