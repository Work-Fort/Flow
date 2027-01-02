// SPDX-License-Identifier: Apache-2.0
// The discussion of a work item as a small chat: messages with the newest at
// the bottom, moves and approvals as quiet lines between them, and the message
// box below.
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { formatDateTime, formatDayTime, formatMessageTime } from '../lib/datetime';
import { errorText } from '../lib/errors';
import { listen } from '../lib/events';
import { releaseFocusOnCleanup } from '../lib/release-focus';
import type { ItemActivity } from '../lib/item-activity';
import type { toneColor } from '../lib/step-tone';
import type { TimelineEntry } from '../lib/timeline';
import type { Comment } from '../stores/media';
import { Markdown } from './markdown';
import { PrincipalAvatar } from './principal-avatar';
import { CommentContent, CommentMenu, CommentUploads, MentionSuggestions } from './work-item-activity';

/** Entries shown at first, and added each time the reader scrolls up to the oldest. */
const PAGE = 30;
/** How near the oldest entry the reader is when older ones are added, in pixels. */
const NEAR = 240;
/** How near the newest entry the reader is when a new one is scrolled into view, in pixels. */
const NEAR_END = 120;

interface Props {
  act: ItemActivity;
  stepName: (id: string) => string;
  stepColor: (id: string) => ReturnType<typeof toneColor>;
  /** The caller may not comment. */
  readOnly?: boolean;
}

export function Discussion(props: Props) {
  const act = untrack(() => props.act);
  const [limit, setLimit] = createSignal(PAGE);
  const shown = createMemo(() => act.timeline().slice(-limit()));

  // The list is laid out from the bottom (see the styles), so scrollTop is 0 at
  // the newest entry and older ones are added without moving what is read.
  const onScroll = listen('scroll', (e: Event) => {
    const el = e.currentTarget as HTMLElement;
    const above = el.scrollHeight - el.clientHeight - Math.abs(el.scrollTop);
    if (above < NEAR && untrack(act.timeline).length > untrack(limit)) setLimit((n) => n + PAGE);
  });

  let scroller: HTMLElement | undefined;
  /** The lowest entry in view, and where it is. */
  function position() {
    if (!scroller) return undefined;
    const end = scroller.getBoundingClientRect().bottom;
    const row = Array.from(scroller.querySelectorAll<HTMLElement>('[data-timeline]')).findLast((r) => r.getBoundingClientRect().top < end);
    return row && { row, top: row.getBoundingClientRect().top, nearEnd: Math.abs(scroller.scrollTop) < NEAR_END };
  }
  // Measured before the change is in the page, and put right after: a new entry
  // comes into view for who is near the end, else what is read stays in place.
  let newest: string | undefined;
  createEffect(
    () => {
      const last = act.timeline().at(-1);
      return { last: last && `${last.kind}:${last.id}`, at: untrack(position) };
    },
    ({ last, at }) => {
      const added = last !== newest;
      newest = last;
      if (!scroller || !at || scroller.scrollTop === 0) return;
      if (added && at.nearEnd) scroller.scrollTop = 0;
      else if (at.row.isConnected) scroller.scrollTop += at.row.getBoundingClientRect().top - at.top;
    }
  );

  function Message(p: { c: Comment }) {
    let row: HTMLElement | undefined;
    const name = () => act.author(p.c);
    return (
      <article class="flow-qv-message" data-timeline="comment" data-comment={p.c.id} data-deleted={p.c.deleted ? '' : undefined} ref={(el: HTMLElement) => (row = el)}>
        <PrincipalAvatar name={name()} />
        <div class="flow-qv-message-main">
          <div class="flow-qv-message-head">
            <strong data-author="">{name()}</strong>
            <span data-void-type="caption">
              <time datetime={p.c.created_at} title={formatDateTime(p.c.created_at)}>{formatMessageTime(p.c.created_at)}</time>
              <Show when={p.c.edited_at && !p.c.deleted}>
                {' '}
                <span data-edited="" title={formatDateTime(p.c.edited_at)}>(edited)</span>
              </Show>
            </span>
            <Show when={p.c.kind !== 'comment'}>
              <void-badge size="sm" color={p.c.kind === 'review' ? 'notice' : 'info'} data-kind-badge="">{p.c.kind}</void-badge>
            </Show>
            <span class="flow-qv-message-menu">
              <CommentMenu act={act} c={p.c} readOnly={props.readOnly} />
            </span>
          </div>
          <CommentContent act={act} c={p.c} row={() => row} />
        </div>
      </article>
    );
  }

  /** A move or an approval. Who made the move, and from where, is in its tooltip. */
  function Line(p: { e: Exclude<TimelineEntry, { kind: 'comment' }> }) {
    const e = p.e;
    const behalf = (id: string | undefined) => (id ? ` (on behalf of ${act.who(id)})` : '');
    if (e.kind === 'transition') {
      const t = e.transition;
      return (
        <div class="flow-qv-line" data-timeline="transition">
          <void-state color={props.stepColor(t.to_step_id)}>
            <span title={`${act.who(t.triggered_by)}${behalf(t.on_behalf_of)}: ${props.stepName(t.from_step_id)} → ${props.stepName(t.to_step_id)}`}>
              Moved to {props.stepName(t.to_step_id)}, <time datetime={t.timestamp}>{formatDayTime(t.timestamp)}</time>
              <Show when={t.reason}><span class="flow-qv-line-note">{t.reason}</span></Show>
            </span>
          </void-state>
          <Show when={t.report}>
            {(r) => (
              <void-collapsible data-timeline="transition-report">
                <void-collapsible-trigger>Report</void-collapsible-trigger>
                <void-collapsible-content><Markdown text={r()} compact /></void-collapsible-content>
              </void-collapsible>
            )}
          </Show>
        </div>
      );
    }
    const a = e.approval;
    const decision = a.decision.charAt(0).toUpperCase() + a.decision.slice(1);
    return (
      <div class="flow-qv-line" data-timeline="approval">
        <void-state color={/approv/i.test(a.decision) ? 'success' : 'error'}>
          <span title={props.stepName(a.step_id)}>
            {decision} by {act.who(a.agent_id)}{behalf(a.on_behalf_of)}, <time datetime={a.timestamp}>{formatDayTime(a.timestamp)}</time>
            <Show when={a.comment}><span class="flow-qv-line-note">{a.comment}</span></Show>
          </span>
        </void-state>
      </div>
    );
  }

  return (
    <void-dropzone
      class="flow-qv-discussion"
      multiple
      paste
      disabled={props.readOnly || act.sending() || undefined}
      ref={[
        listen('void-files', (e: Event) => act.addFiles((e as CustomEvent<{ files: File[] }>).detail?.files ?? [])),
        releaseFocusOnCleanup(),
      ]}
    >
      <div class="flow-qv-scroll" role="log" aria-label="Discussion" tabindex="0" data-drawer-section="comments" ref={[onScroll, (el: HTMLElement) => (scroller = el)]}>
        <div class="flow-qv-messages" data-timeline-list="">
          <Show when={act.comments.error && !act.comments()}>
            <void-banner color="error">
              <void-banner-description>Could not load comments: {errorText(act.comments.error)}</void-banner-description>
            </void-banner>
          </Show>
          <Show when={shown().length === 0}>
            <Show when={act.comments() || !act.comments.loading} fallback={<void-skeleton shape="text" />}>
              <span data-void-type="caption">No activity yet.</span>
            </Show>
          </Show>
          <For each={shown()} keyed={(e) => `${e.kind}:${e.id}`}>
            {(e) => {
              // Keyed by kind and id: a row's kind never changes, its record may (an edit).
              const first = untrack(e);
              return first.kind === 'comment' ? (
                <Message c={(e() as Extract<TimelineEntry, { kind: 'comment' }>).comment} />
              ) : (
                <Line e={first} />
              );
            }}
          </For>
        </div>
      </div>
      <Show when={act.error()}>
        <void-banner color="error">
          <void-banner-description>{act.error()}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={!props.readOnly}>
        <div class="flow-qv-composer" data-drawer-section="discussion">
          <CommentUploads act={act} />
          <Composer act={act} />
          <Show when={act.notice()}>
            <span data-void-type="caption" role="status" data-sharkfin-notice="">{act.notice()}</span>
          </Show>
        </div>
      </Show>
    </void-dropzone>
  );
}

const ICON = {
  viewBox: '0 0 24 24',
  width: '18',
  height: '18',
  fill: 'none',
  stroke: 'currentColor',
  'stroke-width': '1.75',
  'stroke-linecap': 'round',
  'stroke-linejoin': 'round',
  'aria-hidden': 'true',
} as const;

function Composer(props: { act: ItemActivity }) {
  const act = untrack(() => props.act);
  const [picking, setPicking] = createSignal(false);
  return (
    <void-compose-input
      name="comment"
      aria-label="Write a message"
      placeholder="Write a message"
      rows={1}
      value={act.draft().text()}
      allow-empty={act.ready().length > 0 || undefined}
      sending={act.sending() || undefined}
      open={act.suggestions().length > 0 || undefined}
      ref={act.bindComposer}
    >
      <MentionSuggestions act={act} />
      <void-compose-input-actions>
        <void-dropzone-trigger>
          <void-button size="sm" variant="ghost" data-action="attach" aria-label="Attach" title="Attach">
            <svg {...ICON}><path d="M20 11.5l-8.2 8.2a5 5 0 0 1-7.1-7.1l8.6-8.6a3.4 3.4 0 0 1 4.8 4.8l-8.5 8.5a1.7 1.7 0 0 1-2.4-2.4l7.8-7.8" /></svg>
          </void-button>
        </void-dropzone-trigger>
        <void-popover
          side="top"
          align="start"
          close-on-select
          ref={[listen('void-open', () => setPicking(true)), listen('void-close', () => setPicking(false))]}
        >
          <void-popover-trigger>
            <void-button size="sm" variant="ghost" data-action="emoji" aria-label="Emoji" title="Emoji">
              <svg {...ICON}><circle cx="12" cy="12" r="8.5" /><path d="M9 10v.01M15 10v.01M8.5 14.5a4.2 4.2 0 0 0 7 0" /></svg>
            </void-button>
          </void-popover-trigger>
          <void-popover-content>
            <Show when={picking()}>
              <void-emoji-picker
                size="sm"
                ref={listen('void-select', (e: Event) => {
                  const emoji = (e as CustomEvent<{ value?: string }>).detail?.value;
                  if (emoji) act.insert(emoji);
                })}
              />
            </Show>
          </void-popover-content>
        </void-popover>
        <void-spacer></void-spacer>
        <void-button
          class="flow-qv-send"
          size="sm"
          variant="filled"
          type="submit"
          data-action="post-comment"
          aria-label="Send"
          title="Send"
          disabled={!act.canSend() || undefined}
          onClick={() => void act.send()}
        >
          <svg {...ICON}><path d="M12 19V5M6 11l6-6 6 6" /></svg>
        </void-button>
      </void-compose-input-actions>
    </void-compose-input>
  );
}
