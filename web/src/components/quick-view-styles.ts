// SPDX-License-Identifier: Apache-2.0

/** Below this the window fills the screen and the discussion opens as a drawer. */
export const NARROW = '(max-width: 53.99rem)';

/** `void-dialog` has no size this large, and its parts are laid out as one column. */
export const QUICK_VIEW_CSS = `
void-dialog.flow-qv::part(surface) {
  inline-size: min(1280px, calc(100vw - 48px));
  max-inline-size: none;
  block-size: min(808px, calc(100vh - 48px));
  block-size: min(808px, calc(100dvh - 48px));
  max-block-size: none;
  overflow: hidden;
}
/* The header has its own. Not hide-close: that turns Escape off too. */
void-dialog.flow-qv::part(close),
void-drawer.flow-qv-drawer::part(close) { display: none; }

.flow-qv-window { flex: 1; display: flex; flex-direction: column; min-block-size: 0; outline: none; }
.flow-qv-head {
  flex: none;
  display: grid;
  grid-template: "title tools" auto "state moves" auto / minmax(0, 1fr) fit-content(60%);
  align-items: center;
  gap: var(--void-space-4) var(--void-space-6);
  padding: var(--void-space-5) var(--void-space-6) var(--void-space-4);
  border-block-end: 1px solid var(--void-color-border);
}
.flow-qv-head > * { min-inline-size: 0; }
.flow-qv-title { grid-area: title; }
.flow-qv-title void-dialog-title {
  display: -webkit-box;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  overflow: hidden;
  padding: 0;
  border: 0;
  overflow-wrap: anywhere;
  font-size: var(--void-text-xl);
  line-height: 1.3;
}
.flow-qv-title void-dialog-description {
  padding: var(--void-space-1) 0 0;
  border: 0;
  font-size: var(--void-text-sm);
}
.flow-qv-tools { grid-area: tools; align-self: start; display: flex; align-items: center; justify-content: flex-end; gap: var(--void-space-2); }
.flow-qv-state { grid-area: state; display: flex; align-items: center; flex-wrap: wrap; gap: var(--void-space-2) var(--void-space-3); font-weight: var(--void-weight-medium); }
.flow-qv-state void-badge { text-transform: capitalize; }
.flow-qv-moves { grid-area: moves; display: flex; align-items: center; justify-content: flex-end; gap: var(--void-space-3); }
.flow-qv-reason {
  grid-column: 1 / -1;
  display: flex;
  flex-direction: column;
  gap: var(--void-space-3);
  padding: var(--void-space-4);
  border: 1px solid var(--void-color-border-strong);
  border-radius: var(--void-radius-lg);
  background: var(--void-color-page);
}
.flow-qv-reason > div { display: flex; justify-content: flex-end; gap: var(--void-space-3); }
.flow-qv-head > void-banner { grid-column: 1 / -1; }

void-dialog-body.flow-qv-body {
  flex: 1;
  display: grid;
  grid-template-columns: minmax(0, 1fr) min(392px, 36vw);
  grid-template-rows: minmax(0, 1fr);
  padding: 0;
  overflow: hidden;
}
void-dialog-body.flow-qv-body[data-discussion="hidden"] { grid-template-columns: minmax(0, 1fr) auto; }
.flow-qv-main {
  display: flex;
  flex-direction: column;
  gap: var(--void-space-7);
  overflow: hidden auto;
  overscroll-behavior: contain;
  padding: var(--void-space-6) var(--void-space-7);
}
.flow-qv-main > * { flex: none; }
.flow-qv-main:focus-visible, .flow-qv-scroll:focus-visible {
  outline: var(--void-focus-ring-width) solid var(--void-focus-ring-color);
  outline-offset: calc(var(--void-focus-ring-width) * -1);
}
.flow-qv-block { display: flex; flex-direction: column; gap: var(--void-space-3); min-inline-size: 0; overflow-wrap: anywhere; }
/* Running text uses the middle, up to a line that still reads well. */
.flow-qv-block [data-markdown] { --void-measure: 720px; }
.flow-qv-block > h3 { font-size: var(--void-type-body-size); font-weight: var(--void-weight-semibold); }

.flow-qv-person { display: flex; align-items: center; gap: var(--void-space-4); }
.flow-qv-person > div { display: flex; flex-direction: column; min-inline-size: 0; overflow-wrap: anywhere; }
.flow-qv-person strong { font-size: var(--void-text-lg); font-weight: var(--void-weight-semibold); line-height: 1.3; }
.flow-qv-person [data-person="role"] { color: var(--void-color-text-secondary); }

.flow-qv-facts {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr));
  gap: var(--void-space-4);
  margin: 0;
  padding: var(--void-space-4);
  border: 1px solid var(--void-color-border);
  border-radius: var(--void-radius-lg);
}
.flow-qv-facts > div { min-inline-size: 0; }
.flow-qv-main dt {
  color: var(--void-color-text-secondary);
  font-family: inherit;
  font-size: var(--void-text-sm);
  font-weight: var(--void-weight-normal);
  letter-spacing: normal;
  text-transform: none;
}
.flow-qv-facts dd { display: flex; align-items: center; gap: var(--void-space-2); min-block-size: 1.75rem; margin: 0; }
.flow-qv-facts dd > a, .flow-qv-facts dd > button, .flow-qv-ellipsis { min-inline-size: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
/* The picker reads as the name it shows; a press or the keyboard makes it a field. */
.flow-qv-assignee > :not(void-avatar) { flex: 1; min-inline-size: 0; }
.flow-qv-assignee void-combobox::after {
  content: "";
  position: absolute;
  inset-block-start: calc(50% - 0.3rem);
  inset-inline-end: var(--void-space-1);
  inline-size: 0.4rem;
  block-size: 0.4rem;
  border: solid currentColor;
  border-width: 0 1.5px 1.5px 0;
  rotate: 45deg;
  pointer-events: none;
}
.flow-qv-assignee .void-combobox-input {
  block-size: 1.75rem;
  padding-inline: var(--void-space-1) var(--void-space-5);
  border-color: transparent;
  background: transparent;
  font-size: inherit;
  text-overflow: ellipsis;
  cursor: pointer;
}
.flow-qv-assignee .void-combobox-input:hover { background: var(--void-color-bg-hover); }

.flow-qv-tags, .flow-qv-links { display: flex; flex-wrap: wrap; gap: var(--void-space-2) var(--void-space-5); margin: 0; padding: 0; list-style: none; }
.flow-qv-checklist { margin: 0; padding: 0; list-style: none; }
.flow-qv-checklist li { display: flex; align-items: flex-start; gap: var(--void-space-3); padding-block: 0.625rem; }
.flow-qv-checklist li + li { border-block-start: 1px solid var(--void-color-border); }
/* The first line is level with the middle of the mark, whatever the size of the text. */
.flow-qv-checklist li > span { min-inline-size: 0; margin-block-start: calc((1.5rem - 1lh) / 2); overflow-wrap: anywhere; }
.flow-qv-checklist svg { flex: none; stroke: var(--void-color-text-muted); stroke-width: 1.5; }
.flow-qv-checklist [data-task="done"] circle { fill: var(--void-color-success); stroke: none; }
.flow-qv-checklist [data-task="done"] path { stroke: var(--void-color-page); stroke-width: 2; }
.flow-qv-checklist li > .flow-qv-checklist-note { flex: none; max-inline-size: 40%; margin-inline-start: auto; color: var(--void-color-text-secondary); font-size: var(--void-text-sm); text-align: end; }

/* The theme's track is the colour of a hovered row, which hardly shows on a dark window. */
.flow-qv-main .void-progress-track { background: var(--void-color-border-strong); }

/* Pictures of any shape on even cards. */
.flow-qv-main void-image { inline-size: 100%; max-inline-size: 100%; }
.flow-qv-main void-image img { inline-size: 100%; aspect-ratio: 16 / 9; object-fit: contain; }
/* These reach the edges of the card; a press shows what does not fit. */
.flow-qv-main [data-picture] void-image { border: 0; border-end-start-radius: 0; border-end-end-radius: 0; }
.flow-qv-main [data-picture] void-image img { max-block-size: none; object-fit: cover; object-position: top; }
.flow-qv-main [data-picture] void-stack { gap: 0; }
.flow-qv-main [data-picture] void-stack > void-actions { min-block-size: 2.75rem; padding: var(--void-space-1) var(--void-space-3); }

.flow-qv :is(a[href], .flow-qv-link), .flow-qv-drawer a[href] { text-decoration: none; }
.flow-qv :is(a[href], .flow-qv-link):not(void-button > a), .flow-qv-drawer a[href]:not(void-button > a) { color: var(--void-color-success); }
.flow-qv-link { padding: 0; border: 0; background: none; font: inherit; text-align: start; cursor: pointer; }
.flow-qv :is(a[href], .flow-qv-link):not(void-button > a):hover, .flow-qv-drawer a[href]:hover { filter: brightness(1.2); }

.flow-qv-side {
  display: flex;
  flex-direction: column;
  min-block-size: 0;
  min-inline-size: 0;
  border-inline-start: 1px solid var(--void-color-border);
  background: var(--void-color-page);
}
.flow-qv-side-head {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  min-block-size: 3.75rem;
  padding-inline: var(--void-space-4) var(--void-space-3);
  border-block-end: 1px solid var(--void-color-border);
}
.flow-qv-side-head h3 { font-size: var(--void-type-body-size); font-weight: var(--void-weight-semibold); }
[data-discussion="hidden"] .flow-qv-side-head { padding-inline: var(--void-space-2); }

.flow-qv-discussion { flex: 1; display: flex; flex-direction: column; min-block-size: 0; }
/* Laid out from the bottom: it opens at the newest message and stays there as messages arrive. */
.flow-qv-scroll { flex: 1; display: flex; flex-direction: column-reverse; min-block-size: 0; overflow: hidden auto; overscroll-behavior: contain; }
/* A short discussion still starts at the top. */
.flow-qv-messages { display: flex; flex-direction: column; gap: var(--void-space-5); margin-block-end: auto; padding: var(--void-space-5) var(--void-space-4); }
.flow-qv-message { display: flex; gap: var(--void-space-3); }
.flow-qv-message-main { flex: 1; display: flex; flex-direction: column; gap: var(--void-space-1h); min-inline-size: 0; overflow-wrap: anywhere; }
.flow-qv-message-head { display: flex; flex-wrap: wrap; align-items: center; gap: 0 var(--void-space-2); min-block-size: 1.75rem; }
.flow-qv-message void-image img { inline-size: auto; max-inline-size: 100%; max-block-size: 12rem; }
.flow-qv-message-menu { display: inline-flex; gap: var(--void-space-2); margin-inline-start: auto; }
/* Quiet until the message is pointed at or the keyboard is in it. */
@media (hover: hover) {
  .flow-qv-message:not(:hover, :focus-within) .flow-qv-message-menu void-dropdown-menu:not([open]) { opacity: 0; }
}
.flow-qv-line { display: flex; flex-direction: column; gap: var(--void-space-2); padding-inline-start: 0.625rem; color: var(--void-color-text-secondary); font-size: var(--void-text-sm); overflow-wrap: anywhere; }
.flow-qv-line void-state { gap: 1.375rem; color: inherit; font-size: inherit; }
.flow-qv-line void-collapsible { margin-inline-start: 1.875rem; }
.flow-qv-line-note { display: block; }
.flow-qv-composer { flex: none; display: flex; flex-direction: column; gap: var(--void-space-2); padding: var(--void-space-3) var(--void-space-3h, var(--void-space-3)) var(--void-space-4); }
.flow-qv-composer void-compose-input-actions { inline-size: 100%; }
void-button.flow-qv-send { border-radius: var(--void-radius-full); aspect-ratio: 1; padding: 0; }

.flow-qv-bar {
  flex: none;
  display: flex;
  align-items: center;
  gap: var(--void-space-3);
  inline-size: 100%;
  min-block-size: 3.25rem;
  padding: var(--void-space-3) var(--void-space-4) max(var(--void-space-3), env(safe-area-inset-bottom));
  border: 0;
  border-block-start: 1px solid var(--void-color-border);
  background: none;
  color: inherit;
  font: inherit;
  text-align: start;
  cursor: pointer;
}
.flow-qv-bar svg { flex: none; }
.flow-qv-bar span { flex: 1; min-inline-size: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--void-color-text-secondary); }

/* Above the on-screen keyboard, whose height the component writes. */
void-drawer.flow-qv-drawer::part(surface) {
  block-size: min(90dvh, calc(100dvh - var(--flow-qv-keyboard, 0px) - var(--void-space-4)));
  inset-block-end: var(--flow-qv-keyboard, 0px);
  border-radius: var(--void-radius-xl) var(--void-radius-xl) 0 0;
  overflow: hidden;
}
.flow-qv-drawer void-drawer-title { display: flex; align-items: center; justify-content: space-between; padding: var(--void-space-3) var(--void-space-3) var(--void-space-3) var(--void-space-4); }
.flow-qv-drawer void-drawer-body { display: flex; flex-direction: column; min-block-size: 0; padding: 0; overflow: hidden; }

@media ${NARROW} {
  void-dialog.flow-qv::part(surface) {
    inline-size: 100vw;
    block-size: 100vh;
    block-size: 100dvh;
    margin: 0;
    border: 0;
    border-radius: 0;
  }
  .flow-qv-head {
    grid-template: "tools" auto "title" auto "state" auto / minmax(0, 1fr);
    gap: var(--void-space-2h);
    padding: var(--void-space-2) var(--void-space-4) var(--void-space-3);
  }
  .flow-qv-tools { flex-direction: row-reverse; justify-content: space-between; margin-inline: calc(-1 * var(--void-space-2)); }
  .flow-qv-title void-dialog-title { -webkit-line-clamp: 3; }
  .flow-qv-title void-dialog-description { padding: 0; }
  .flow-qv-moves { grid-area: auto; }
  .flow-qv-moves > void-button { flex: 1; }
  .flow-qv-moves:empty { display: none; }
  void-dialog-body.flow-qv-body, void-dialog-body.flow-qv-body[data-discussion="hidden"] { grid-template: minmax(0, 1fr) / minmax(0, 1fr); }
  .flow-qv-main { gap: var(--void-space-6); padding: var(--void-space-4); }
  .flow-qv-facts { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  /* Two pictures to a row; the gallery sets its own width inline. */
  .flow-qv-main void-card-grid { --void-card-grid-min: 9rem !important; gap: var(--void-space-3); }
  .flow-qv-main void-card:not([data-picture]) void-card-body { padding: var(--void-space-3); }
}
`;
