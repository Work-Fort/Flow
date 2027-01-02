// SPDX-License-Identifier: Apache-2.0
/// <reference types="vite/client" />
// The web UI keeps nothing in the browser. This scans its source; the setup file
// next to it watches every test at run time.
import { describe, expect, it } from 'vitest';

const sources = import.meta.glob<string>(['../src/**/*', '../index.html'], { query: '?raw', import: 'default', eager: true });

const member = (object: string, name: string) => `\\b${object}\\s*(?:(?:\\?|!)?\\.\\s*${name}\\b|(?:\\?\\.)?\\[\\s*['"\`]${name}['"\`])`;
const BANNED = new RegExp(
  [
    '\\b(?:localStorage|sessionStorage|indexedDB|cookieStore)\\b',
    member('(?:window|globalThis|self)', 'caches'),
    '\\bcaches\\s*\\??\\.\\s*(?:open|match|has|delete|keys)\\b',
    member('document', 'cookie'),
  ].join('|')
);

/**
 * Blanks the lines that are only a comment, keeping the line numbers. A comment
 * after code stays: telling it from a string such as 'image/*' takes a parser,
 * and a wrong guess would hide code.
 */
const withoutComments = (code: string) =>
  code.replace(/^[ \t]*\{?\/\*[\s\S]*?\*\//gm, (c) => c.replace(/[^\n]/g, '')).replace(/^[ \t]*\/\/.*$/gm, '');

const violations = (file: string, code: string) =>
  withoutComments(code)
    .split('\n')
    .flatMap((line, i) => (BANNED.test(line) ? [`${file}:${i + 1}: ${line.trim()}`] : []));

describe('browser storage in the source', () => {
  it('is not used by any file', () => {
    expect(Object.keys(sources).length).toBeGreaterThan(100);
    expect(Object.entries(sources).flatMap(([file, code]) => violations(file, code))).toEqual([]);
  });

  it.each([
    'localStorage.getItem(k)',
    'globalThis.localStorage?.setItem(k, v)',
    "window['sessionStorage']",
    'const { localStorage: s } = window;',
    'indexedDB.open(k)',
    'window.caches.open(k)',
    'globalThis?.caches',
    "self['caches']",
    'await caches.open(k)',
    'document.cookie = v',
    "document['cookie']",
    'cookieStore.get(k)',
    "const accept = 'image/*'; localStorage.clear(); /* x */",
    "const url = 'https://x'; localStorage.clear();",
    '/* x */ localStorage.clear();',
  ])('is found in %s', (code) => {
    expect(violations('f', `\n${code}`)).toHaveLength(1);
  });

  it.each(['// localStorage', '  /* localStorage\n * document.cookie\n */', '{/* sessionStorage */}', 'const caches = new Map(); caches.get(k)', 'session cookie'])(
    'is not found in %s',
    (code) => {
      expect(violations('f', code)).toEqual([]);
    }
  );
});
