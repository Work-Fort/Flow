// SPDX-License-Identifier: Apache-2.0
import type { Page } from '@playwright/test';

/**
 * What is wider than it may be: the page itself, or something that sticks out
 * of the window or dialog it is in without a container of its own that scrolls
 * or cuts it off on purpose. Empty when all fits.
 */
export function overflowing(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const out: string[] = [];
    const root = document.documentElement;
    if (root.scrollWidth > root.clientWidth) out.push(`page: ${root.scrollWidth} > ${root.clientWidth}`);
    const name = (el: Element) => `${el.tagName.toLowerCase()}${el.id ? `#${el.id}` : ''}${[...el.classList].map((c) => `.${c}`).join('')}${el.getAttribute('data-action') ? `[${el.getAttribute('data-action')}]` : ''}`;
    const walk = (node: Element | ShadowRoot, right: number, left: number) => {
      for (const el of node.childNodes) {
        if (el instanceof Text && el.data.trim()) {
          const range = document.createRange();
          range.selectNodeContents(el);
          const text = range.getBoundingClientRect();
          if (text.width > 1 && (text.right > right + 1 || text.left < left - 1)) {
            out.push(`text "${el.data.trim().slice(0, 30)}": ${Math.round(text.left)} to ${Math.round(text.right)}, allowed ${Math.round(left)} to ${Math.round(right)}`);
          }
        }
        if (!(el instanceof Element)) continue;
        const style = getComputedStyle(el);
        if (style.display === 'none' || style.visibility === 'hidden') continue;
        const box = el.getBoundingClientRect();
        // Text for screen readers only.
        if (style.clipPath !== 'none') continue;
        const shown = box.width > 1 && box.height > 1;
        if (shown && (box.right > right + 1 || box.left < left - 1)) {
          out.push(`${name(el)}: ${Math.round(box.left)} to ${Math.round(box.right)}, allowed ${Math.round(left)} to ${Math.round(right)}`);
          continue;
        }
        // Only these may hold something wider than themselves.
        if (['auto', 'scroll'].includes(style.overflowX)) {
          if (el.matches('.flow-qv-main, .flow-qv-scroll, void-dialog-body, void-drawer-body') && el.scrollWidth > el.clientWidth) out.push(`${name(el)} scrolls: ${el.scrollWidth} > ${el.clientWidth}`);
          continue;
        }
        if (style.textOverflow === 'ellipsis' && style.overflowX === 'hidden') continue;
        const surface = el instanceof HTMLDialogElement || style.overflowX === 'hidden';
        const inner: [number, number] = surface ? [box.right, box.left] : el.matches('void-card, td, void-tag') ? [box.right, left] : [right, left];
        if (el instanceof SVGElement) continue;
        if (el.shadowRoot) walk(el.shadowRoot, ...inner);
        // Slotted content is laid out inside the dialog, not beside it.
        const dialog = el.shadowRoot?.querySelector('dialog')?.getBoundingClientRect();
        if (dialog && dialog.width > 0) walk(el, dialog.right, dialog.left);
        else walk(el, ...inner);
      }
    };
    walk(document.body, root.clientWidth, 0);
    return out;
  });
}
