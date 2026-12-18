// SPDX-License-Identifier: Apache-2.0
// Generic ordered stack of collapsible sections with optional divider bars
// between them (e.g. a cutline). Domain-agnostic for upstreaming to
// @voidable/ui: it only knows sections, headings and bodies.
import { createSignal, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';

export type StackedTone = 'default' | 'accent' | 'muted';

export interface StackedSection {
  id: string;
  /** `divider` renders a labelled bar instead of a section. */
  kind?: 'section' | 'divider';
  title: JSX.Element;
  /** Short tag beside the title (e.g. "#1"). */
  badge?: string;
  /** Item count shown at the end of the header. */
  count?: number;
  /** Secondary header text (dates, scope). */
  meta?: JSX.Element;
  /** Header-end controls. */
  actions?: JSX.Element;
  tone?: StackedTone;
  /** Whether the section can be collapsed. */
  collapsible?: boolean;
  /** Initial collapsed state. */
  collapsed?: boolean;
  body?: () => JSX.Element;
}

export interface StackedSectionsProps {
  sections: StackedSection[];
  label?: string;
}

export function StackedSections(props: StackedSectionsProps) {
  const [overrides, setOverrides] = createSignal<Record<string, boolean>>({});
  const isCollapsed = (s: StackedSection) => !!s.collapsible && (overrides()[s.id] ?? !!s.collapsed);
  const toggle = (s: StackedSection) => setOverrides((o) => ({ ...o, [s.id]: !isCollapsed(s) }));

  return (
    <div class="stacked-sections" role="region" aria-label={props.label ?? 'Sections'}>
      <For each={props.sections}>
        {(s) => (
          <Show
            when={s.kind !== 'divider'}
            fallback={
              <div class="stacked-divider" role="separator" aria-label={typeof s.title === 'string' ? s.title : undefined} data-section={s.id}>
                <span class="stacked-divider-label">{s.title}</span>
                <Show when={s.meta}>
                  <span class="stacked-divider-meta">{s.meta}</span>
                </Show>
              </div>
            }
          >
            <section
              class={['stacked-section', `stacked-section--${s.tone ?? 'default'}`, { 'stacked-section--collapsed': isCollapsed(s) }]}
              data-section={s.id}
            >
              <header class="stacked-section-head">
                <Show
                  when={s.collapsible}
                  fallback={<span class="stacked-section-title">{s.title}</span>}
                >
                  <button
                    type="button"
                    class="stacked-section-toggle"
                    aria-expanded={isCollapsed(s) ? 'false' : 'true'}
                    onClick={() => toggle(s)}
                  >
                    <span class="stacked-section-caret" aria-hidden="true">{isCollapsed(s) ? '▸' : '▾'}</span>
                    <span class="stacked-section-title">{s.title}</span>
                  </button>
                </Show>
                <Show when={s.badge}>
                  <void-badge size="sm" variant={s.tone === 'accent' ? 'filled' : 'outline'} color={s.tone === 'accent' ? 'info' : 'default'}>
                    {s.badge}
                  </void-badge>
                </Show>
                <Show when={s.meta}>
                  <span class="stacked-section-meta">{s.meta}</span>
                </Show>
                <span class="stacked-section-spacer" />
                <Show when={s.actions}>
                  <span class="stacked-section-actions">{s.actions}</span>
                </Show>
                <Show when={s.count !== undefined}>
                  <span class="stacked-section-count" aria-label={`${s.count} items`}>{s.count}</span>
                </Show>
              </header>
              <Show when={!isCollapsed(s) && s.body}>
                <div class="stacked-section-body">{s.body!()}</div>
              </Show>
            </section>
          </Show>
        )}
      </For>
    </div>
  );
}
