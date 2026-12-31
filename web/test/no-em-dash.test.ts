// SPDX-License-Identifier: Apache-2.0
/// <reference types="vite/client" />
import { describe, expect, it } from 'vitest';

const sources = import.meta.glob<string>('../src/**/*.{ts,tsx}', { query: '?raw', import: 'default', eager: true });

/** Blanks comments, keeping the line numbers. */
const withoutComments = (code: string) => code.replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, '')).replace(/(^|\s)\/\/.*$/gm, '$1');

describe('UI text', () => {
  it('has no em dash outside comments', () => {
    expect(Object.keys(sources).length).toBeGreaterThan(50);
    const found = Object.entries(sources).flatMap(([file, code]) =>
      withoutComments(code)
        .split('\n')
        .flatMap((line, i) => (/\u2014|&mdash;|\\u2014/.test(line) ? [`${file}:${i + 1}`] : []))
    );
    expect(found).toEqual([]);
  });
});
