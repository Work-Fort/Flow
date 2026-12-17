// SPDX-License-Identifier: Apache-2.0
// Solid 2 removed the `on:*` JSX namespace. Custom element events (such as
// @voidable/ui's `void-input`, `void-change`, `void-close`) are bound with a
// ref directive instead: `<void-input ref={listen('void-input', handler)} />`.
import { onCleanup } from 'solid-js';

/**
 * Ref directive that adds a DOM event listener and removes it when the
 * owning component or branch is disposed.
 */
export function listen<E extends Event = Event>(type: string, handler: (e: E) => void) {
  // Setup phase runs under the component's owner, so the cleanup is owned.
  let target: Element | undefined;
  const listener = (e: Event) => handler(e as E);
  onCleanup(() => target?.removeEventListener(type, listener));
  return (el: Element) => {
    target = el;
    el.addEventListener(type, listener);
  };
}
