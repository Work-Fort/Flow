// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { describe, expect, it } from 'vitest';
import { Markdown } from '../src/components/markdown';
import { parseMarkdown, previewText, safeLink } from '../src/lib/markdown';

function html(text: string): string {
  return el(text)
    .innerHTML.replace(/<!---->/g, '') // Solid's markers
    .replaceAll(' style="max-inline-size: var(--void-measure);"', ''); // has its own test
}

function el(text: string): Element {
  const host = document.createElement('div');
  render(() => <Markdown text={text} />, host);
  flush();
  return host.querySelector('void-prose')!;
}

describe('Markdown formatting', () => {
  it('renders headings below the page title, emphasis, code and line breaks', () => {
    expect(html('# Top #\n\nSome **bold *both***, _em_, ~~old~~ and `a * b`\nnext')).toBe(
      '<h2>Top</h2><p>Some <strong>bold <em>both</em></strong>, <em>em</em>, <del>old</del> and <code>a * b</code><br>next</p>'
    );
    expect(html('Title\n===\n\nSub\n---\n\n***')).toBe('<h2>Title</h2><h3>Sub</h3><hr>');
  });

  it('leaves identifiers, channel references and lone markers alone', () => {
    const s = 'work_item_id and #flow#242, 2 * 3 * 4, a*, [x], ~5';
    expect(el(s).textContent).toBe(s);
    expect(el(s).querySelector('em, a, h2')).toBeNull();
    expect(html('\\*not em\\* &amp; &lt;b&gt;')).toBe('<p>*not em* &amp; &lt;b&gt;</p>');
  });

  it('renders nested lists, also when nested by two spaces', () => {
    expect(html('1. one\n  - sub\n    - deep\n2. two\n   more')).toBe(
      '<ol><li>one<ul><li>sub<ul><li>deep</li></ul></li></ul></li><li>two<br>more</li></ol>'
    );
    expect(html('3) three')).toBe('<ol start="3"><li>three</li></ol>');
    expect(html('- a\n\n- b')).toBe('<ul><li><p>a</p></li><li><p>b</p></li></ul>');
    expect(html('- a\n\npara')).toBe('<ul><li>a</li></ul><p>para</p>');
  });

  it('renders checklists as marks, not as controls that look switched off', () => {
    const list = el('- [x] done\n- [ ] open');
    expect(list.querySelector('input')).toBeNull();
    expect(Array.from(list.querySelectorAll('[role="img"]')).map((m) => m.getAttribute('aria-label'))).toEqual(['Done', 'Not done']);
    expect(Array.from(el('- [x] done\n- plain').querySelectorAll('li')).map((li) => li.style.listStyle.includes('none'))).toEqual([true, false]);
  });

  it('keeps running text to a readable line, and gives tables and code the whole width', () => {
    const md = el('text\n\n- a\n\n1. b\n\n- [ ] c\n\n> q\n\n```\ncode\n```\n\n| a |\n|---|\n| 1 |');
    const width = (sel: string) => Array.from(md.querySelectorAll<HTMLElement>(sel)).map((e) => e.style.maxInlineSize || e.style.getPropertyValue('max-inline-size'));
    for (const sel of [':scope > p', ':scope > ul', ':scope > ol', ':scope > blockquote']) {
      expect(width(sel).length).toBeGreaterThan(0);
      expect(new Set(width(sel))).toEqual(new Set(['var(--void-measure)']));
    }
    expect(width(':scope > pre, :scope > void-table, blockquote > p')).toEqual(['', '', '']);
  });

  it('renders tables with alignment and escaped pipes', () => {
    const t = el('Intro\n| a | b |\n|---|--:|\n| `x \\| y` | **2** |\n| only |\n\nafter');
    expect(Array.from(t.querySelectorAll('th, td')).map((c) => c.innerHTML)).toEqual(['a', 'b', '<code>x | y</code>', '<strong>2</strong>', 'only']);
    expect((t.querySelectorAll('td')[1] as HTMLElement).style.textAlign).toBe('end');
    expect(Array.from(t.querySelectorAll('p')).map((p) => p.textContent)).toEqual(['Intro', 'after']);
  });

  it('keeps code blocks verbatim, closed or not', () => {
    expect(el('```sh\n# **no** <b>\n\n  x\n```\ntext').querySelector('pre')!.textContent).toBe('# **no** <b>\n\n  x');
    expect(el('- item\n  ```\n  code\n  ```').querySelector('li pre')!.textContent).toBe('code');
    expect(el('~~~\nopen').querySelector('pre')!.textContent).toBe('open');
    expect(el('    indented').querySelector('pre')!.textContent).toBe('indented');
  });

  it('nests Markdown in quotes, lists and links', () => {
    expect(html('> ## Q\n> - **a `b`**\n>   > inner')).toBe(
      '<blockquote><h3>Q</h3><ul><li><strong>a <code>b</code></strong><blockquote><p>inner</p></blockquote></li></ul></blockquote>'
    );
    expect(el('[**bold** _x_](https://a.test)').querySelector('a')!.innerHTML).toBe('<strong>bold</strong> <em>x</em>');
  });
});

describe('Markdown links', () => {
  it('opens other sites in a new tab without opener or referrer', () => {
    for (const s of ['[x](https://a.test/p "T")', '<https://a.test/p>', 'see https://a.test/p.', '(https://a.test/p)', '**https://a.test/p**']) {
      const a = el(s).querySelector('a')!;
      expect(a.getAttribute('href')).toBe('https://a.test/p');
      expect(a.getAttribute('target')).toBe('_blank');
      expect(a.getAttribute('rel')).toBe('noopener noreferrer');
    }
    expect(el('https://a.test/x_(y)').querySelector('a')!.getAttribute('href')).toBe('https://a.test/x_(y)');
  });

  it('keeps links of this app and mailto in place', () => {
    for (const [s, href] of [
      ['[x](/flow/work-items/wi_1?project_id=p#a)', '/flow/work-items/wi_1?project_id=p#a'],
      [`[x](${location.origin}/flow)`, '/flow'],
      ['[x](mailto:a@b.test)', 'mailto:a@b.test'],
    ]) {
      const a = el(s).querySelector('a')!;
      expect(a.getAttribute('href')).toBe(href);
      expect(a.hasAttribute('target')).toBe(false);
    }
  });

  it.each([
    'javascript:alert(1)',
    'JaVaScRiPt:alert(1)',
    'java\\script:alert(1)',
    '<java script:alert(1)>',
    '\u0001javascript:alert(1)',
    'javascript&colon;alert(1)',
    'data:text/html,<script>alert(1)</script>',
    'vbscript:x',
    'file:///etc/passwd',
    'blob:https://a.test/1',
    '//evil.test/x',
    '/\\\\evil.test',
    'relative/path',
  ])('does not link %s', (url) => {
    expect(el(`[label](${url})`).querySelector('a')).toBeNull();
    expect(el(`![label](${url})`).querySelector('a, img')).toBeNull();
    // A URL inside the text may still be linked, but only as itself.
    for (const a of Array.from(el(`<${url}>`).querySelectorAll('a'))) expect(a.getAttribute('href')).toMatch(/^https:/);
  });

  it('judges the parsed URL, not its spelling', () => {
    expect(safeLink('/\t/evil.test')).toBeNull();
    expect(safeLink('/\\evil.test')).toBeNull();
    expect(safeLink('https:evil')).toBeNull();
    expect(safeLink('')).toBeNull();
  });
});

describe('Markdown safety', () => {
  it.each([
    '<script>alert(1)</script>',
    '<img src=x onerror=alert(1)>',
    '<a href="javascript:alert(1)" onclick="alert(1)">x</a>',
    '<svg/onload=alert(1)><iframe src=/x></iframe>',
    '<!-- hidden --><style>*{display:none}</style>',
  ])('shows %s as text', (s) => {
    for (const text of [s, `**${s}**`, `- ${s}`, `# ${s}`, `| ${s} |\n|---|\n| ${s} |`, `> ${s}`, `[${s}](/flow)`]) {
      const out = el(text);
      expect(out.querySelector('script, img, svg, iframe, style, [onerror], [onclick], [onload]')).toBeNull();
      expect(out.querySelector('a[href^="javascript"]')).toBeNull();
    }
    expect(el(s).textContent).toBe(s);
  });

  it('cannot break out of an attribute', () => {
    const a = el('[x](https://a.test/"onmouseover="alert(1))').querySelector('a');
    expect(a!.getAttributeNames().sort()).toEqual(['href', 'rel', 'target']);
    expect(el('```x" onload="y\ncode\n```').querySelector('pre')!.hasAttribute('onload')).toBe(false);
  });

  it('offers images as links, so that nothing loads from other hosts', () => {
    const out = el('![chart](https://track.test/p.png) [![badge](https://ci.test/b.svg)](https://ci.test)');
    expect(out.querySelector('img')).toBeNull();
    expect(Array.from(out.querySelectorAll('a')).map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
      ['chart', 'https://track.test/p.png'],
      ['badge', 'https://ci.test/'],
    ]);
  });

  it('parses hostile and very long text in bounded time and depth', () => {
    const n = 40_000;
    const hostile = [
      '*'.repeat(n), '*a '.repeat(n), 'a* '.repeat(n), '**a _b '.repeat(n), '*a**'.repeat(n), '_*~~'.repeat(n),
      '['.repeat(n), '![a'.repeat(n) + '](/x)'.repeat(n), '[a](/x'.repeat(n), '[]('.repeat(n), '`a``'.repeat(n), '`'.repeat(n),
      '<http://'.repeat(n), 'http://'.repeat(n), '> '.repeat(n), '- '.repeat(n), '#'.repeat(n) + 'x', '# ' + '#'.repeat(n) + 'x',
      '- a\n'.repeat(n), '> a\n'.repeat(n), '| a '.repeat(n) + '\n' + '|-'.repeat(n) + '\n' + '| b\n'.repeat(n), ' '.repeat(n) + 'x', '&amp;'.repeat(n), '- -'.repeat(n) + 'x',
    ];
    for (const s of hostile) {
      const t0 = performance.now();
      const tree = parseMarkdown(s);
      expect(performance.now() - t0, s.slice(0, 12)).toBeLessThan(2000);
      expect(() => JSON.stringify(tree)).not.toThrow();
    }
  });

  it('renders long text whole, and as plain text beyond the limit', () => {
    const para = 'Lorem **ipsum** dolor.\n\n';
    const long = el(para.repeat(2000));
    expect(long.querySelectorAll('p').length).toBe(2000);
    const huge = `# x\n${'y'.repeat(200_000)}`;
    const out = el(huge);
    expect(out.getAttribute('data-markdown')).toBe('plain');
    expect(out.textContent).toBe(huge);
  });
});

describe('previewText', () => {
  it('gives the first line with text, without its formatting', () => {
    expect(previewText('**Done**, see [the log](https://example.com) and @flow-dev')).toBe('Done, see the log and @flow-dev');
    expect(previewText('\n- first\n- second')).toBe('first');
    expect(previewText('> quoted')).toBe('quoted');
    expect(previewText('')).toBe('');
  });
});
