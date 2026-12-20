// SPDX-License-Identifier: Apache-2.0
// Generic view-shell chrome: a page head (title + actions), a toolbar with
// extra controls, a segmented view switcher and a search box, then the
// active view. Domain-agnostic. Render it as the first child of a
// `<void-page>`.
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
  /** Extra controls rendered before the view switcher (e.g. pickers). */
  controls?: JSX.Element;
  /** Primary actions (e.g. "New Item"). */
  actions?: JSX.Element;
  children: JSX.Element;
}

export function ViewShell(props: ViewShellProps) {
  return (
    <>
      <void-page-head>
        <Show when={props.title}>
          <h1>{props.title}</h1>
        </Show>
        {props.summary}
        <void-actions>{props.actions}</void-actions>
      </void-page-head>
      <void-toolbar label="View controls">
        {props.controls}
        <Show when={props.views.length > 1}>
          <void-segmented-control
            size="sm"
            aria-label="View"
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
        <Show when={props.onQueryChange}>
          <void-spacer></void-spacer>
          <void-input
            type="search"
            size="sm"
            aria-label="Search"
            placeholder={props.searchPlaceholder ?? 'Search…'}
            value={props.query ?? ''}
            ref={listen('void-input', (e: Event) => props.onQueryChange?.(eventValue(e)))}
          ></void-input>
        </Show>
      </void-toolbar>
      {props.children}
    </>
  );
}
