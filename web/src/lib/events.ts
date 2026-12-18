// SPDX-License-Identifier: Apache-2.0
// Solid 2 removed the `on:*` JSX namespace. Custom element events (such as
// @voidable/ui's `void-input`, `void-change`, `void-close`) are bound with a
// ref directive instead: `ref={listen('void-input', handler)}` on the element.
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

/** `detail.value` of a `void-input` / `void-change` event (falls back to the target's value). */
export function eventValue(e: Event): string {
  const v = (e as CustomEvent<{ value?: unknown }>).detail?.value;
  if (typeof v === 'string') return v;
  if (Array.isArray(v)) return v.join(',');
  return (e.target as HTMLInputElement | null)?.value ?? '';
}

/** `detail.checked` of a `void-checkbox` / `void-switch` `void-change` event. */
export function eventChecked(e: Event): boolean {
  const c = (e as CustomEvent<{ checked?: boolean }>).detail?.checked;
  return typeof c === 'boolean' ? c : !!(e.target as HTMLInputElement | null)?.checked;
}
