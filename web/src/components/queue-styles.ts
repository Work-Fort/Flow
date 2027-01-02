// SPDX-License-Identifier: Apache-2.0

/** Below this the Action Queue is a plain list instead of a table. */
export const PHONE = '(max-width: 47.99rem)';

/** Width of the table below which the eight columns of All Issues are stacked. */
export const ALL_STACK = '60rem';

export const QUEUE_CSS = `
.flow-aq-bar { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: var(--void-space-3) var(--void-space-5); }
.flow-aq-bar > void-toolbar { flex: 0 1 24rem; min-inline-size: 0; }
void-segmented-control.flow-aq-due { --void-control-radius: var(--void-radius-full); padding: 3px; }
.flow-aq-due void-segmented-control-item { border: 1px solid transparent; white-space: nowrap; }
.flow-aq-due void-segmented-control-item[aria-checked="true"] {
  border-color: var(--void-color-accent);
  background: color-mix(in srgb, var(--void-color-accent) 18%, transparent);
}
.flow-aq-due .flow-aq-count { display: inline-block; min-inline-size: 3ch; margin-inline-start: var(--void-space-1); text-align: center; }
.flow-aq-title { display: -webkit-box; -webkit-box-orient: vertical; -webkit-line-clamp: 2; overflow: hidden; overflow-wrap: anywhere; font-weight: var(--void-weight-medium); }
.flow-aq-board > void-row-text > span { max-inline-size: 16rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
/* All Issues has eight columns: those with names give way, so the table never makes the page
   wider, and the title keeps enough room to read. Below ALL_STACK the rows are stacked. */
.flow-aq-all td:is(:nth-child(1), :nth-child(2), [data-assignee]) { overflow-wrap: anywhere; }
.flow-aq-all td void-badge { max-inline-size: 100%; white-space: normal; }
.flow-aq-all th { white-space: normal; }
.flow-aq-all td:first-child > void-row-text { min-inline-size: 16cqi; }
.flow-aq-all td > void-actions { flex-wrap: wrap; }
.flow-aq-all td:last-child > void-actions { justify-content: flex-end; }
.flow-aq-count { margin-inline-start: var(--void-space-2); font-size: var(--void-text-sm); font-weight: var(--void-weight-normal, 400); color: var(--void-color-text-secondary); font-variant-numeric: tabular-nums; }
.flow-aq-overdue { color: var(--void-color-error); }

/* The day headings stand in for the column names, which stay for screen readers. */
.flow-aq-grouped thead { position: absolute; inline-size: 1px; block-size: 1px; overflow: hidden; clip-path: inset(50%); }
.flow-aq-grouped tbody > tr[data-heading] > th {
  position: static;
  padding-block: var(--void-space-5) var(--void-space-2);
  border: 0;
  background: none;
  text-align: start;
  text-transform: none;
  letter-spacing: normal;
  font-family: var(--void-font-sans);
  font-size: var(--void-type-body-size);
  font-weight: var(--void-weight-semibold, 600);
}
.flow-aq-grouped tbody > tr[data-heading] > th:not(.flow-aq-overdue) { color: var(--void-color-text); }
.flow-aq-grouped tbody > tr[data-heading], .flow-aq-grouped tbody > tr[data-heading]:hover > th { background: none; }
/* Where the rows are stacked blocks, the row has the space and the line. */
void-table.flow-aq-grouped tbody > tr[data-heading] { padding-block: 0; border: 0; }

.flow-aq-quiet, .flow-aq-more button {
  display: inline-flex;
  align-items: center;
  gap: var(--void-space-2);
  padding: var(--void-space-1) 0;
  border: 0;
  background: none;
  font: inherit;
  cursor: pointer;
}
.flow-aq-quiet { color: var(--void-color-text-secondary); }
.flow-aq-quiet:hover { color: var(--void-color-text); }
.flow-aq-more { margin: 0; color: var(--void-color-text-secondary); }
.flow-aq-more button { margin-inline-start: var(--void-space-3); color: var(--void-color-accent); }
:is(.flow-aq-quiet, .flow-aq-more button):focus-visible { outline: var(--void-focus-ring-width) solid var(--void-focus-ring-color); outline-offset: 2px; border-radius: var(--void-radius-sm); }

.flow-aq-list h2 { margin: var(--void-space-5) 0 var(--void-space-1); font-size: var(--void-type-body-size); font-weight: var(--void-weight-semibold, 600); }
.flow-aq-list > section:first-child h2 { margin-block-start: 0; }
.flow-aq-list ul { margin: 0; padding: 0; list-style: none; }
.flow-aq-list li { display: flex; align-items: center; gap: var(--void-space-3); padding-block: var(--void-space-3); border-block-end: 1px solid var(--void-color-border); cursor: pointer; }
.flow-aq-list li > div { flex: 1; min-inline-size: 0; overflow-wrap: anywhere; }
.flow-aq-list li a { color: inherit; text-decoration: none; }
.flow-aq-list li svg { flex: none; }
.flow-aq-list li [data-void-type] { display: block; }
/* In line with the cells of the table above, whose lines are as wide. */
@media not all and ${PHONE} {
  .flow-aq-blocked > .flow-aq-quiet, .flow-aq-blocked li { padding-inline: var(--void-space-2); }
}

@media ${PHONE} {
  /* The title keeps its actions beside it. */
  void-page-head.flow-aq-head > h1 { grid-column: 1; }
  void-page-head.flow-aq-head > void-actions:has(> :nth-child(2)) { grid-area: 1 / 2; margin-block-start: 0; }
  .flow-aq-title { -webkit-line-clamp: 3; }
  .flow-aq-bar > * { flex: 1 1 100%; }
  void-segmented-control.flow-aq-due { display: flex; flex-wrap: nowrap; overflow-x: auto; }
  .flow-aq-due void-segmented-control-item { flex: 1 0 auto; padding-inline: var(--void-space-2); min-block-size: 2.5rem; }
}
`;
