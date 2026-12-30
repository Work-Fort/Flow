// SPDX-License-Identifier: Apache-2.0
// Generic ordered stack of collapsible sections with optional labelled
// dividers between them (e.g. a cutline). Domain-agnostic for upstreaming to
// @voidable/ui: it only knows sections, headings and bodies.
//
// Each section is a `<void-section>` whose `<void-section-head>` carries the
// title, a `<void-badge>`, meta text and an aside of actions, count and the
// collapse toggle (a ghost `<void-button>` with `aria-expanded`: the head
// holds other controls, so it cannot itself be a `<void-collapsible-trigger>`).
// Dividers are labelled `<void-divider>`s.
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
  /** Block content between the head and the body (e.g. a progress bar);
   *  shown when the section is collapsed too. */
  detail?: JSX.Element;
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
  /** Heading level of the sections; default 3. Use 4 for a stack inside a
   *  section: its headings are smaller than those of the section around it. */
  level?: 3 | 4;
}

/** The theme gives h3 and h4 in a section head one size; a nested stack steps down. */
const NESTED_HEADING = { 'font-size': 'var(--void-type-body-size)', 'line-height': 'var(--void-type-body-leading)' };

const textOf = (el: JSX.Element) => (typeof el === 'string' || typeof el === 'number' ? String(el) : undefined);

export function StackedSections(props: StackedSectionsProps) {
  const [overrides, setOverrides] = createSignal<Record<string, boolean>>({});
  const isCollapsed = (s: StackedSection) => !!s.collapsible && (overrides()[s.id] ?? !!s.collapsed);
  const toggle = (s: StackedSection) => setOverrides((o) => ({ ...o, [s.id]: !isCollapsed(s) }));

  return (
    <void-stack gap="stack" role="region" aria-label={props.label ?? 'Sections'}>
      <For each={props.sections}>
        {(s) => (
          <Show
            when={s.kind !== 'divider'}
            fallback={
              <void-divider
                data-section={s.id}
                label={[textOf(s.title), textOf(s.meta)].filter(Boolean).join(' · ') || undefined}
              ></void-divider>
            }
          >
            <void-section data-section={s.id}>
              <void-section-head>
                <Show when={props.level === 4} fallback={<h3>{heading(s)}</h3>}>
                  <h4 style={NESTED_HEADING}>{heading(s)}</h4>
                </Show>
                <Show when={s.meta}>
                  <p data-void-type="caption">{s.meta}</p>
                </Show>
                <void-actions>
                  {s.actions}
                  <Show when={s.count !== undefined}>
                    <void-badge size="sm" variant="outline" data-section-count>{s.count}</void-badge>
                  </Show>
                  {/* The theme hangs a trailing ghost button past the edge; the zero margin keeps it on the edge. */}
                  <Show when={s.collapsible}>
                    <void-button
                      variant="ghost"
                      size="sm"
                      data-section-toggle
                      style={{ 'margin-inline-end': '0' }}
                      aria-expanded={isCollapsed(s) ? 'false' : 'true'}
                      aria-controls={`section-${s.id}`}
                      aria-label={`${isCollapsed(s) ? 'Expand' : 'Collapse'} ${textOf(s.title) ?? 'section'}`}
                      onClick={() => toggle(s)}
                    >
                      {isCollapsed(s) ? '▸' : '▾'}
                    </void-button>
                  </Show>
                </void-actions>
              </void-section-head>
              <Show when={s.detail}>{s.detail}</Show>
              <Show when={!isCollapsed(s) && s.body}>
                <void-stack id={`section-${s.id}`}>{s.body!()}</void-stack>
              </Show>
            </void-section>
          </Show>
        )}
      </For>
    </void-stack>
  );

  function heading(s: StackedSection) {
    return (
      <>
        {s.title}
        <Show when={s.badge}>
          {' '}
          <void-badge
            size="sm"
            data-section-badge
            variant={s.tone === 'accent' ? 'filled' : 'outline'}
            color={s.tone === 'accent' ? 'info' : 'default'}
          >
            {s.badge}
          </void-badge>
        </Show>
      </>
    );
  }
}
