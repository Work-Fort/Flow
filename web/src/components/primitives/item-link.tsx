// SPDX-License-Identifier: Apache-2.0
// A real link to a work item: a plain click opens it in place through
// `onOpen`; a modifier or middle click keeps the browser's default so the
// item can open in a new tab or window.
import type { JSX } from '@solidjs/web';

export interface ItemLinkProps {
  href: string;
  onOpen: () => void;
  label?: string;
  children: JSX.Element;
}

export function isPlainClick(e: MouseEvent): boolean {
  return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;
}

export function ItemLink(props: ItemLinkProps) {
  return (
    <a
      href={props.href}
      data-action="open-item"
      aria-label={props.label}
      onClick={(e: MouseEvent) => {
        if (!isPlainClick(e)) return;
        e.preventDefault();
        props.onOpen();
      }}
    >
      {props.children}
    </a>
  );
}
