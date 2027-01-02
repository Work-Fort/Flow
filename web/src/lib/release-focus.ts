// SPDX-License-Identifier: Apache-2.0
import { onCleanup } from 'solid-js';

/**
 * Blurs the focused element when it is inside `el`. WebKitGTK can crash when a
 * text field is hidden or removed while it has the focus
 * (https://bugs.webkit.org/show_bug.cgi?id=279313), so call this before a
 * dialog or drawer closes.
 */
export function releaseFocus(el: Element | undefined): void {
  // The app may be in a shadow root, whose focus the document does not show.
  const active = (el?.getRootNode() as Partial<DocumentOrShadowRoot> | undefined)?.activeElement;
  if (active instanceof HTMLElement && el!.contains(active)) active.blur();
}

/** Ref directive: releases the focus inside the element before its owner removes it. */
export function releaseFocusOnCleanup() {
  // Setup phase runs under the component's owner, as in `listen`.
  let target: Element | undefined;
  onCleanup(() => releaseFocus(target));
  return (el: Element) => {
    target = el;
  };
}
