// SPDX-License-Identifier: Apache-2.0
// Fails every test that touches browser storage: the UI keeps its state in
// Flow. An access is recorded before it throws, so code that catches the error
// fails the test too.
import { afterEach, expect } from 'vitest';

const accesses: string[] = [];

/** The accesses since the last call, which then no longer fail the test. */
export const takeStorageAccesses = (): string[] => accesses.splice(0);

function ban(target: object, name: string) {
  const refuse = () => {
    accesses.push(name);
    throw new Error(`${name} is banned: keep the state in Flow (stores/preferences.ts)`);
  };
  Object.defineProperty(target, name, { configurable: true, get: refuse, set: refuse });
}

for (const name of ['localStorage', 'sessionStorage', 'indexedDB', 'caches', 'cookieStore']) ban(globalThis, name);
ban(document, 'cookie');

afterEach(() => {
  expect(takeStorageAccesses(), 'browser storage was used').toEqual([]);
});
