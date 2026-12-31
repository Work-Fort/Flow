// SPDX-License-Identifier: Apache-2.0
// Generic view-shell chrome: a page head (title, picker and actions on one
// line, a summary under it), a one-line toolbar (search box, filters, view
// switcher), the applied filters, then the active view. Domain-agnostic.
import { For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { eventValue, listen } from '../../lib/events';

export interface ViewOption {
  id: string;
  label: string;
}

export interface ViewShellProps {
  title?: JSX.Element;
  /** Shown under the title (e.g. a progress summary). */
  summary?: JSX.Element;
  views: ViewOption[];
  activeView: string;
  onViewChange: (id: string) => void;
  query?: string;
  onQueryChange?: (q: string) => void;
  searchPlaceholder?: string;
  /** A picker beside the primary actions. */
  controls?: JSX.Element;
  /** The button that opens the filters. */
  filters?: JSX.Element;
  /** The applied filters, under the toolbar. */
  chips?: JSX.Element;
  /** Primary actions (e.g. "New Item"). */
  actions?: JSX.Element;
  children: JSX.Element;
}

export function ViewShell(props: ViewShellProps) {
  return (
    <void-stack gap="stack">
      <void-page-head>
        <Show when={props.title}>
          <h1>{props.title}</h1>
        </Show>
        {props.summary}
        {/* On the title's line only, not across the summary; a narrow page still puts it on a row of its own. */}
        <void-actions style={{ 'grid-row-end': 'span 1', 'align-self': 'center' }}>
          {props.controls}
          {props.actions}
        </void-actions>
      </void-page-head>
      <void-toolbar label="View controls" style={{ 'flex-wrap': 'nowrap' }}>
        <Show when={props.onQueryChange}>
          <void-input
            type="search"
            size="sm"
            aria-label={props.searchPlaceholder ?? 'Search'}
            placeholder={props.searchPlaceholder ?? 'Search…'}
            style={{ flex: '1 1 6rem', 'min-inline-size': '0', 'max-inline-size': '24rem' }}
            value={props.query ?? ''}
            ref={listen('void-input', (e: Event) => props.onQueryChange?.(eventValue(e)))}
          ></void-input>
        </Show>
        {props.filters}
        <Show when={props.views.length > 1}>
          <void-segmented-control
            size="sm"
            aria-label="View"
            style={{ flex: 'none', 'white-space': 'nowrap' }}
            value={props.activeView}
            ref={listen('void-change', (e: Event) => {
              const v = eventValue(e);
              if (v) props.onViewChange(v);
            })}
          >
            <For each={props.views}>
              {(v) => (
                <void-segmented-control-item value={v.id} data-view={v.id}>
                  {v.label}
                </void-segmented-control-item>
              )}
            </For>
          </void-segmented-control>
        </Show>
      </void-toolbar>
      {props.chips}
      {props.children}
    </void-stack>
  );
}
