// SPDX-License-Identifier: Apache-2.0
// Which "@name" in a text is a mention. Goes by syntax only, with the token
// rules of Chat: nobody is looked up, so a name that doesn't exist (or that
// the viewer may not see) looks like any other.

export type MentionSegment = { text: string } | { mention: string };

// Before it: the start, white space or an opening mark, so not "a@b.com".
// After it: not the rest of a package ("@scope/pkg"), a domain or a longer name.
const MENTION_RE = /(?<![^\s([{"'])@([A-Za-z0-9][A-Za-z0-9_-]*)(?![A-Za-z0-9_/@-]|\.[A-Za-z0-9])/g;

/**
 * Splits text into plain runs and mentions (names without the "@").
 * `atStart`: whether a mention may begin the text, false when something
 * other than a space comes right before it.
 */
export function splitMentions(text: string, atStart = true): MentionSegment[] {
  const out: MentionSegment[] = [];
  let last = 0;
  for (const m of text.matchAll(MENTION_RE)) {
    if (m.index === 0 && !atStart) continue;
    if (m.index > last) out.push({ text: text.slice(last, m.index) });
    out.push({ mention: m[1] });
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push({ text: text.slice(last) });
  return out;
}
