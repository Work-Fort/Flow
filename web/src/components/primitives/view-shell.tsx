// SPDX-License-Identifier: Apache-2.0
// Generic view-shell chrome: a title, a segmented view switcher, a search
// box and an actions slot above the active view. Domain-agnostic.
import { For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';

export interface ViewOption {
  id: string;
  label: string;
}

export interface ViewShellProps {
  title?: JSX.Element;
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
    <div class="view-shell">
      <div class="view-shell-head">
        <Show when={props.title}>
          <h2 class="view-shell-title">{props.title}</h2>
        </Show>
        <div class="view-shell-actions">{props.actions}</div>
      </div>
      <div class="view-shell-toolbar" role="toolbar" aria-label="View controls">
        {props.controls}
        <Show when={props.views.length > 1}>
          <div class="view-shell-switcher" role="group" aria-label="View">
            <For each={props.views}>
              {(v) => (
                <void-button
                  size="sm"
                  variant={props.activeView === v.id ? 'filled' : 'outline'}
                  aria-pressed={props.activeView === v.id ? 'true' : 'false'}
                  data-view={v.id}
                  onClick={() => props.onViewChange(v.id)}
                >
                  {v.label}
                </void-button>
              )}
            </For>
          </div>
        </Show>
        <Show when={props.onQueryChange}>
          <input
            type="search"
            class="view-shell-search"
            aria-label="Search"
            placeholder={props.searchPlaceholder ?? 'Search…'}
            value={props.query ?? ''}
            onInput={(e: Event) => props.onQueryChange?.((e.target as HTMLInputElement).value)}
          />
        </Show>
      </div>
      <div class="view-shell-body">{props.children}</div>
    </div>
  );
}
