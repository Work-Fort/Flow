// SPDX-License-Identifier: Apache-2.0
// Markdown of descriptions, fields and comments, parsed to a tree that
// components/markdown.tsx renders as elements. The text is untrusted: there
// is no HTML output anywhere, so markup in it stays text, and link targets
// pass `safeLink`. Covers the GitHub flavour people write here: headings,
// nested lists, checklists, tables, code, quotes, links, emphasis. A single
// line break is kept, as in GitHub comments.
//
// Runs on the main thread over text of any length, so every scan is linear
// (or bounded) and nesting is capped.

import { splitMentions } from './mentions';

export type Inline =
  | { t: 'text'; v: string }
  | { t: 'br' }
  | { t: 'code'; v: string }
  | { t: 'mention'; name: string }
  | { t: 'em' | 'strong' | 'del'; c: Inline[] }
  | { t: 'link'; href: string; external: boolean; c: Inline[] };

export type Align = 'start' | 'center' | 'end' | undefined;

export interface ListItem {
  /** Set for checklist items. */
  checked?: boolean;
  c: Block[];
}

export type Block =
  | { t: 'p'; c: Inline[] }
  | { t: 'heading'; level: number; c: Inline[] }
  | { t: 'code'; lang: string; v: string }
  | { t: 'quote'; c: Block[] }
  | { t: 'list'; ordered: boolean; start: number; tight: boolean; items: ListItem[] }
  | { t: 'table'; align: Align[]; head: Inline[][]; rows: Inline[][][] }
  | { t: 'hr' };

const MAX_BLOCK_DEPTH = 12;
const MAX_INLINE_DEPTH = 16;
const MAX_BRACKETS = 64;
const MAX_URL = 2000;

export interface SafeLink {
  href: string;
  external: boolean;
}

/**
 * The link target when it is safe to offer: http(s), mailto, or a path of
 * this app ("/flow/…"). Null for everything else (javascript:, data:,
 * protocol-relative and document-relative URLs).
 */
export function safeLink(raw: string, origin: string = globalThis.location?.origin ?? ''): SafeLink | null {
  const s = raw.trim();
  const absolute = /^(https?:\/\/|mailto:)/i.test(s);
  if (!s || s.length > MAX_URL || (!absolute && !s.startsWith('/'))) return null;
  let u: URL;
  try {
    u = absolute ? new URL(s) : new URL(s, origin);
  } catch {
    return null;
  }
  if (u.protocol === 'mailto:') return { href: u.href, external: false };
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return null;
  // Judged on the parsed URL: "//host", "/\host" and "/<tab>/host" all leave the app.
  if (u.origin === origin) return { href: u.pathname + u.search + u.hash, external: false };
  return absolute ? { href: u.href, external: true } : null;
}

// --- inline ---------------------------------------------------------------

type DelimChar = '*' | '_' | '~';
type Delim = { t: 'delim'; ch: DelimChar; n: number; both: boolean; run: number };
type Open = { t: 'open'; image: boolean };
type Item = Inline | Delim | Open;

const ENTITIES: Record<string, string> = { amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", '#39': "'", nbsp: '\u00a0' };
const PUNCT = /[\p{P}\p{S}]/u;
const isSpace = (c: string) => c === '' || /\s/.test(c);

const depthCache = new WeakMap<object, number>();
function depthOf(list: Inline[]): number {
  let d = 0;
  for (const n of list) if ('c' in n) d = Math.max(d, depthCache.get(n) ?? 1);
  return d;
}

/** Inline nodes of finished items: leftover markers become the text they were. */
function settle(items: Item[]): Inline[] {
  const out: Inline[] = [];
  for (const it of items) {
    const n: Inline = it.t === 'delim' ? { t: 'text', v: it.ch.repeat(it.n) } : it.t === 'open' ? { t: 'text', v: it.image ? '![' : '[' } : it;
    const last = out[out.length - 1];
    if (n.t === 'text' && last?.t === 'text') out[out.length - 1] = { t: 'text', v: last.v + n.v };
    else out.push(n);
  }
  return out;
}

function unlink(list: Inline[]): Inline[] {
  return list.flatMap((n): Inline[] => {
    if (n.t === 'link') return unlink(n.c);
    if (!('c' in n)) return [n];
    const next = { ...n, c: unlink(n.c) };
    depthCache.set(next, depthOf(next.c) + 1);
    return [next];
  });
}

/** Parses `(dest "title")` at `i`; null when it is not a link tail. */
function linkTail(s: string, i: number): { dest: string; end: number } | null {
  if (s[i] !== '(') return null;
  const limit = Math.min(s.length, i + MAX_URL + 500);
  let p = i + 1;
  while (p < limit && /[ \n]/.test(s[p])) p++;
  let dest = '';
  if (s[p] === '<') {
    for (p++; p < limit && s[p] !== '>'; p++) {
      if (s[p] === '\n' || s[p] === '<') return null;
      dest += s[p];
    }
    if (s[p] !== '>') return null;
    p++;
  } else {
    let parens = 0;
    const from = p;
    for (; p < limit; p++) {
      const c = s.charCodeAt(p);
      if (c <= 32) break;
      if (c === 92 /* \ */) p++;
      else if (c === 40 /* ( */) parens++;
      else if (c === 41 /* ) */ && parens-- === 0) break;
    }
    if (p >= limit) return null;
    dest = s.slice(from, p).replace(/\\([!-/:-@[-`{-~])/g, '$1');
  }
  while (p < limit && /[ \n]/.test(s[p])) p++;
  const close = { '"': '"', "'": "'", '(': ')' }[s[p]];
  if (close) {
    for (p++; p < limit && s[p] !== close; p++) if (s[p] === '\\') p++;
    p++;
    while (p < limit && /[ \n]/.test(s[p])) p++;
  }
  return p < limit && s[p] === ')' ? { dest, end: p + 1 } : null;
}

/** End of a bare URL: trailing punctuation and unbalanced ")" belong to the sentence. */
function trimUrl(url: string): string {
  let end = url.length;
  let depth = 0;
  for (const c of url) depth += c === '(' ? 1 : c === ')' ? -1 : 0;
  for (; end > 0; end--) {
    const c = url[end - 1];
    if (c === ')' && depth < 0) depth++;
    else if (!/[?!.,:;*_~'"\]]/.test(c)) break;
  }
  return url.slice(0, end);
}

/** Finds the mentions in text. A link keeps its text whole, and code is no text. */
function withMentions(list: Inline[]): Inline[] {
  return list.flatMap((n, i): Inline[] => {
    if (n.t === 'text') {
      const atStart = i === 0 || list[i - 1].t === 'br';
      return splitMentions(n.v, atStart).map((s): Inline => ('mention' in s ? { t: 'mention', name: s.mention } : { t: 'text', v: s.text }));
    }
    return n.t === 'em' || n.t === 'strong' || n.t === 'del' ? [{ ...n, c: withMentions(n.c) }] : [n];
  });
}

/** Parses the inline Markdown of one block. */
export function parseInline(s: string): Inline[] {
  const out: Item[] = [];
  // Positions in `out` of markers that may still open something.
  const openers: Record<DelimChar, number[]> = { '*': [], _: [], '~': [] };
  let brackets: number[] = [];
  // Where each length of backtick run occurs, to find a closing run at once.
  const ticks = new Map<number, number[]>();
  for (const m of s.matchAll(/`+/g)) {
    const list = ticks.get(m[0].length);
    if (list) list.push(m.index);
    else ticks.set(m[0].length, [m.index]);
  }
  for (const list of ticks.values()) list.reverse();

  const text = (v: string) => {
    const last = out[out.length - 1];
    if (last?.t === 'text') last.v += v;
    else if (v) out.push({ t: 'text', v });
  };
  /** Takes the items after position `at` off the stack, with their markers. */
  const take = (at: number): Inline[] => {
    for (const list of Object.values(openers)) while (list.length && list[list.length - 1] > at) list.pop();
    while (brackets.length && brackets[brackets.length - 1] > at) brackets.pop();
    return settle(out.splice(at + 1));
  };
  const link = (target: SafeLink, c: Inline[]) => {
    const node: Inline = { t: 'link', href: target.href, external: target.external, c };
    depthCache.set(node, depthOf(c) + 1);
    out.push(node);
  };

  function delimiter(i: number): number {
    const ch = s[i] as DelimChar;
    let end = i + 1;
    while (s[end] === ch) end++;
    let n = end - i;
    const run = n;
    const before = s[i - 1] ?? '';
    const after = s[end] ?? '';
    const left = !isSpace(after) && (!PUNCT.test(after) || isSpace(before) || PUNCT.test(before));
    const right = !isSpace(before) && (!PUNCT.test(before) || isSpace(after) || PUNCT.test(after));
    // snake_case is not emphasis.
    let canOpen = left && (ch !== '_' || !right || PUNCT.test(before));
    let canClose = right && (ch !== '_' || !left || PUNCT.test(after));
    if (ch === '~' && n !== 2) canOpen = canClose = false;

    const stack = openers[ch];
    while (canClose && n > 0 && stack.length) {
      const at = stack[stack.length - 1];
      const o = out[at] as Delim;
      if ((o.both || canOpen) && (o.run + run) % 3 === 0 && (o.run % 3 !== 0 || run % 3 !== 0)) break;
      const use = o.n >= 2 && n >= 2 ? 2 : 1;
      if (depthOf(out.slice(at + 1) as Inline[]) >= MAX_INLINE_DEPTH) {
        stack.length = 0;
        break;
      }
      const c = take(at);
      o.n -= use;
      n -= use;
      if (o.n === 0) {
        out.pop();
        stack.pop();
      }
      const node: Inline = { t: ch === '~' ? 'del' : use === 2 ? 'strong' : 'em', c };
      depthCache.set(node, depthOf(c) + 1);
      out.push(node);
    }
    if (n > 0) {
      if (canOpen) {
        stack.push(out.length);
        out.push({ t: 'delim', ch, n, both: canClose, run });
      } else text(ch.repeat(n));
    }
    return end;
  }

  const bare = /https?:\/\/[^\s<>`|]+/iy;
  const angle = /<((?:https?:\/\/|mailto:)[^\s<>]+)>/iy;
  const entity = /&(#?\w{1,6});/y;

  let i = 0;
  while (i < s.length) {
    const c = s[i];
    switch (c) {
      case '\\': {
        const next = s[i + 1] ?? '';
        if (next === '\n') {
          i++;
          continue;
        }
        if (next && next < '\x7f' && PUNCT.test(next)) {
          text(next);
          i += 2;
          continue;
        }
        break;
      }
      case '\n': {
        const last = out[out.length - 1];
        if (last?.t === 'text') last.v = last.v.trimEnd();
        out.push({ t: 'br' });
        i++;
        while (s[i] === ' ' || s[i] === '\t') i++;
        continue;
      }
      case '`': {
        let end = i + 1;
        while (s[end] === '`') end++;
        const runs = ticks.get(end - i) ?? [];
        while (runs.length && runs[runs.length - 1] < end) runs.pop();
        const close = runs[runs.length - 1];
        if (close === undefined) {
          text(s.slice(i, end));
          i = end;
          continue;
        }
        let v = s.slice(end, close).replace(/\n/g, ' ');
        if (v.length > 2 && v.startsWith(' ') && v.endsWith(' ') && v.trim()) v = v.slice(1, -1);
        out.push({ t: 'code', v });
        i = close + (end - i);
        continue;
      }
      case '*':
      case '_':
      case '~':
        i = delimiter(i);
        continue;
      case '!':
      case '[': {
        const image = c === '!';
        if (image && s[i + 1] !== '[') break;
        brackets.push(out.length);
        if (brackets.length > MAX_BRACKETS) brackets.shift();
        out.push({ t: 'open', image });
        i += image ? 2 : 1;
        continue;
      }
      case ']': {
        const at = brackets.pop();
        if (at === undefined) break;
        const image = (out[at] as Open).image;
        const tail = linkTail(s, i + 1);
        if (!tail) break;
        const children = settle(unlink(take(at)));
        out.pop();
        const target = safeLink(tail.dest);
        // Images are offered as links: showing one would fetch it, and tell
        // its host who reads the item.
        if (image && !children.length) children.push({ t: 'text', v: 'Image' });
        if (target) link(target, children);
        else out.push(...children);
        // A link cannot sit inside another one.
        if (!image) brackets = brackets.filter((b) => (out[b] as Open).image);
        i = tail.end;
        continue;
      }
      case '<': {
        angle.lastIndex = i;
        const m = angle.exec(s);
        const target = m && safeLink(m[1]);
        if (!target) break;
        link(target, [{ t: 'text', v: m[1].replace(/^mailto:/i, '') }]);
        i = angle.lastIndex;
        continue;
      }
      case '&': {
        entity.lastIndex = i;
        const m = entity.exec(s);
        const v = m && ENTITIES[m[1]];
        if (!v) break;
        text(v);
        i = entity.lastIndex;
        continue;
      }
      case 'h':
      case 'H': {
        if (/\w/.test(s[i - 1] ?? '')) break;
        bare.lastIndex = i;
        const m = bare.exec(s);
        if (!m) break;
        const url = trimUrl(m[0]);
        const target = safeLink(url);
        if (target) link(target, [{ t: 'text', v: url }]);
        else text(url);
        i += url.length;
        continue;
      }
    }
    text(c);
    i++;
  }
  return withMentions(settle(out));
}

// --- blocks ---------------------------------------------------------------

const FENCE = /^ {0,3}(`{3,}|~{3,})(.*)$/;
const HEADING = /^ {0,3}(#{1,6})(?:[ \t]|$)/;
const HR = /^ {0,3}(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/;
const QUOTE = /^ {0,3}>/;
const MARKER = /^( *)([-+*]|\d{1,9}[.)])(?=[ \t]|$)/;

const isBlank = (l: string) => l.trim() === '';
const indentOf = (l: string) => l.length - l.trimStart().length;

/** Cells of a table row: split at `|` that is not escaped. */
function cells(line: string): string[] {
  let l = line.trim();
  if (l.startsWith('|')) l = l.slice(1);
  if (l.endsWith('|') && !l.endsWith('\\|')) l = l.slice(0, -1);
  return l.split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, '|'));
}

function tableAlign(lines: string[], i: number): Align[] | null {
  const head = lines[i];
  const rule = lines[i + 1];
  if (!head?.includes('|') || !rule || !/^[\s|:-]+$/.test(rule) || !rule.includes('-')) return null;
  const marks = cells(rule);
  if (!marks.every((m) => /^:?-+:?$/.test(m)) || marks.length !== cells(head).length) return null;
  return marks.map((m) => (m.endsWith(':') ? (m.startsWith(':') ? 'center' : 'end') : m.startsWith(':') ? 'start' : undefined));
}

/** Whether line `i` starts a block that ends a paragraph above it. */
function interrupts(lines: string[], i: number): boolean {
  const l = lines[i];
  if (HEADING.test(l) || QUOTE.test(l) || HR.test(l) || isFence(l)) return true;
  const m = MARKER.exec(l);
  if (m && m[1].length < 4 && l.length > m[0].length && (!/\d/.test(m[2]) || /^1\D$/.test(m[2]))) return true;
  return !!tableAlign(lines, i);
}

function isFence(l: string): RegExpExecArray | null {
  const m = FENCE.exec(l);
  return m && !(m[1][0] === '`' && m[2].includes('`')) ? m : null;
}

function parseBlocks(lines: string[], depth: number): Block[] {
  const out: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (isBlank(line)) {
      i++;
      continue;
    }

    const fence = isFence(line);
    if (fence) {
      const indent = indentOf(line);
      const [, mark, info] = fence;
      const body: string[] = [];
      for (i++; i < lines.length; i++) {
        const t = lines[i].trim();
        if (t.length >= mark.length && t === mark[0].repeat(t.length) && indentOf(lines[i]) < 4) break;
        body.push(lines[i].slice(Math.min(indent, indentOf(lines[i]))));
      }
      i++;
      out.push({ t: 'code', lang: info.trim().split(/\s/)[0], v: body.join('\n') });
      continue;
    }

    if (indentOf(line) >= 4) {
      const body: string[] = [];
      for (; i < lines.length && (isBlank(lines[i]) || indentOf(lines[i]) >= 4); i++) body.push(lines[i].slice(4));
      while (body.length && isBlank(body[body.length - 1])) body.pop();
      out.push({ t: 'code', lang: '', v: body.join('\n') });
      continue;
    }

    const heading = HEADING.exec(line);
    if (heading) {
      const body = line.trim().slice(heading[1].length).trim();
      let end = body.length;
      while (body[end - 1] === '#') end--;
      const bare = body.slice(0, end);
      out.push({ t: 'heading', level: heading[1].length, c: parseInline(bare === '' || /\s$/.test(bare) ? bare.trim() : body) });
      i++;
      continue;
    }

    if (HR.test(line)) {
      out.push({ t: 'hr' });
      i++;
      continue;
    }

    if (depth < MAX_BLOCK_DEPTH && QUOTE.test(line)) {
      const body: string[] = [];
      for (; i < lines.length && !isBlank(lines[i]); i++) {
        if (QUOTE.test(lines[i])) body.push(lines[i].replace(/^ {0,3}> ?/, ''));
        else if (isBlank(body[body.length - 1]) || interrupts(lines, i)) break;
        else body.push(lines[i]);
      }
      out.push({ t: 'quote', c: parseBlocks(body, depth + 1) });
      continue;
    }

    const marker = depth < MAX_BLOCK_DEPTH ? MARKER.exec(line) : null;
    if (marker) {
      const kind = marker[2].slice(-1);
      const ordered = /\d/.test(marker[2]);
      const base = marker[1].length;
      const items: ListItem[] = [];
      let tight = true;
      while (i < lines.length) {
        const m = MARKER.exec(lines[i]);
        if (!m || m[1].length > base + 1 || m[2].slice(-1) !== kind || HR.test(lines[i])) break;
        const rest = lines[i].slice(m[0].length);
        const pad = indentOf(rest);
        const width = m[0].length + (pad >= 1 && pad <= 4 && !isBlank(rest) ? pad : 1);
        const body = [lines[i].slice(width)];
        let strip = 0;
        for (i++; i < lines.length; i++) {
          const l = lines[i];
          const afterBlank = isBlank(body[body.length - 1]);
          if (isBlank(l)) body.push('');
          // Two spaces are enough to nest, also below "1. ".
          else if (indentOf(l) >= Math.min(width, base + 2)) {
            strip ||= Math.min(width, indentOf(l));
            body.push(l.slice(Math.min(strip, indentOf(l))));
          }
          else if (!afterBlank && !MARKER.test(l) && !interrupts(lines, i)) body.push(l.trimStart());
          else break;
        }
        const gap = isBlank(body[body.length - 1]) && body.length > 1;
        while (body.length > 1 && isBlank(body[body.length - 1])) body.pop();
        const box = /^\[([ xX])\](?=\s)/.exec(body[0]);
        if (box) body[0] = body[0].slice(4);
        const c = parseBlocks(body, depth + 1);
        // Loose: a blank line between items, or between paragraphs of one.
        const next = i < lines.length ? MARKER.exec(lines[i]) : null;
        if (gap && next && next[1].length <= base + 1 && next[2].slice(-1) === kind) tight = false;
        if (c.filter((b) => b.t === 'p').length > 1) tight = false;
        items.push(box ? { checked: box[1] !== ' ', c } : { c });
      }
      if (items.length) {
        out.push({ t: 'list', ordered, start: ordered ? parseInt(marker[2], 10) : 1, tight, items });
        continue;
      }
    }

    const align = tableAlign(lines, i);
    if (align) {
      const head = cells(line).map(parseInline);
      const rows: Inline[][][] = [];
      for (i += 2; i < lines.length && !isBlank(lines[i]) && lines[i].includes('|'); i++) {
        rows.push(cells(lines[i]).slice(0, head.length).map(parseInline));
      }
      out.push({ t: 'table', align, head, rows });
      continue;
    }

    const body = [line.trim()];
    let level = 0;
    for (i++; i < lines.length && !isBlank(lines[i]); i++) {
      const underline = /^ {0,3}(=+|-+)\s*$/.exec(lines[i]);
      if (underline) {
        level = underline[1][0] === '=' ? 1 : 2;
        i++;
        break;
      }
      if (interrupts(lines, i)) break;
      body.push(lines[i].trim());
    }
    const c = parseInline(body.join('\n'));
    out.push(level ? { t: 'heading', level, c } : { t: 'p', c });
  }
  return out;
}

/** Parses Markdown text to blocks. */
export function parseMarkdown(text: string): Block[] {
  const lines = text
    .replace(/\r\n?/g, '\n')
    .split('\n')
    .map((l) => l.replace(/^[ \t]+/, (ws) => ws.replace(/\t/g, '    ')));
  return parseBlocks(lines, 0);
}

function inlineText(nodes: Inline[]): string {
  return nodes.map((n) => (n.t === 'mention' ? `@${n.name}` : n.t === 'br' ? ' ' : 'v' in n ? n.v : inlineText(n.c))).join('');
}

/** The first line of Markdown as plain text, for a one-line preview. */
export function previewText(text: string): string {
  const find = (blocks: Block[]): string => {
    for (const b of blocks) {
      const found =
        b.t === 'p' || b.t === 'heading' ? inlineText(b.c)
        : b.t === 'code' ? b.v
        : b.t === 'quote' ? find(b.c)
        : b.t === 'list' ? find(b.items.flatMap((it) => it.c))
        : b.t === 'table' ? b.head.map(inlineText).join(' ')
        : '';
      if (found.trim()) return found.trim();
    }
    return '';
  };
  return find(parseMarkdown(text.slice(0, 500)));
}
