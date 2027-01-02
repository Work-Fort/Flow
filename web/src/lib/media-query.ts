// SPDX-License-Identifier: Apache-2.0
import { createSignal, onCleanup, type Accessor } from 'solid-js';

/** Whether a CSS media query matches, kept up to date. False where there is no `matchMedia`. */
export function createMediaQuery(query: string): Accessor<boolean> {
  const list = typeof matchMedia === 'function' ? matchMedia(query) : undefined;
  const [matches, setMatches] = createSignal(!!list?.matches);
  const update = () => setMatches(!!list?.matches);
  list?.addEventListener('change', update);
  onCleanup(() => list?.removeEventListener('change', update));
  return matches;
}
