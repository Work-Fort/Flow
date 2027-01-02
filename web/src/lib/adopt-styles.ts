// SPDX-License-Identifier: Apache-2.0

const adopted = new Set<string>();

/**
 * Adds CSS rules to the page, once, for what inline styles can't say. A
 * constructed sheet needs no <link> from the host and no CSP exception.
 */
export function adoptStyles(css: string): void {
  // jsdom has no constructed sheets.
  if (adopted.has(css) || !('adoptedStyleSheets' in document)) return;
  adopted.add(css);
  const sheet = new CSSStyleSheet();
  sheet.replaceSync(css);
  document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
}
