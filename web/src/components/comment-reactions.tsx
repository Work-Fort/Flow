// SPDX-License-Identifier: Apache-2.0
// The Chat reactions under a comment whose notice was posted there: the same
// pills, people and picker as on the message in Chat.
import { createMemo, createSignal, For, onCleanup, onSettled, Show, untrack } from 'solid-js';
import type { CustomMediaAsset, CustomMediaRef, ReactionGroup } from '@workfort/proto';
import { adoptStyles } from '../lib/adopt-styles';
import { listen } from '../lib/events';
import {
  formatReactors,
  groupSelector,
  isDenied,
  NotReadError,
  pickerEntries,
  QUICK_REACTIONS,
  reactionKey,
  SharkfinAPIError,
  type ReactionReads,
  type ReactionRow,
  type ReactionSelector,
  type SharkfinReactionsAPI,
} from '../lib/sharkfin-reactions';

const SEARCH_DEBOUNCE_MS = 150;
const GLYPH = { 'inline-size': '1.25em', 'block-size': '1.25em', 'object-fit': 'contain', 'vertical-align': 'middle' } as const;

/**
 * The add button is the same pill as the small void-reactions beside it, as in
 * Chat (`.sf-msg__react-add`): keep in step with Voidable's reaction.css.
 */
const CSS = `
.flow-react-add {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  box-sizing: border-box;
  min-block-size: var(--void-control-height-sm);
  margin: 0;
  padding: 0 var(--void-control-padding-sm);
  border: var(--void-control-border-width) solid var(--void-control-border);
  border-radius: var(--void-radius-full);
  background: var(--void-color-control-fill);
  color: var(--void-color-text-secondary);
  cursor: pointer;
  transition: background var(--void-duration-fast) var(--void-ease-in-out);
}
.flow-react-add:hover { background: color-mix(in srgb, var(--void-color-accent) 22%, transparent); }
.flow-react-add:focus-visible {
  outline: var(--void-focus-ring-width) solid var(--void-focus-ring-color);
  outline-offset: var(--void-focus-ring-offset);
}
.flow-react-add svg { flex-shrink: 0; inline-size: 20px; block-size: 20px; }
@media (any-pointer: coarse) {
  .flow-react-add { position: relative; min-block-size: var(--void-control-height, 2.25rem); }
  /* The tap area Voidable gives a reaction in a bar, under the controls beside it. */
  .flow-react-add::before {
    content: '';
    position: absolute;
    z-index: -2;
    inset: 50% auto auto 50%;
    translate: -50% -50%;
    min-inline-size: var(--void-hit-target);
    min-block-size: var(--void-hit-target);
  }
}
`;

/** Pills are as high as a thumb wherever there is a touch screen, as in Chat. */
const thumbSized = () =>
  typeof matchMedia === 'function' && matchMedia('(any-pointer: coarse)').matches
    ? { 'min-block-size': 'var(--void-control-height, 2.25rem)' }
    : undefined;

/** A custom emoji: its picture, its name once retired, a blank when the viewer may not see it. */
function CustomEmoji(props: { base: string; picture: CustomMediaRef; fallbackName: string }) {
  const [failed, setFailed] = createSignal(false);
  const name = () => props.picture.name || props.fallbackName;
  return (
    <Show
      when={!props.picture.redacted && name()}
      fallback={
        <svg style={GLYPH} viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.35" role="img" aria-label="Custom emoji you can't see">
          <rect x="2" y="2" width="12" height="12" rx="3" stroke-dasharray="2.5 2" />
        </svg>
      }
    >
      <Show when={props.picture.mediaUrl && !failed()} fallback={<span>:{name()}:</span>}>
        <picture>
          <Show when={props.picture.stillUrl}>
            <source media="(prefers-reduced-motion: reduce)" srcset={props.base + props.picture.stillUrl} />
          </Show>
          <img
            style={GLYPH}
            src={props.base + props.picture.mediaUrl}
            alt={props.picture.altText || `:${name()}:`}
            title={`:${name()}:`}
            loading="lazy"
            draggable="false"
            ref={listen('error', () => setFailed(true))}
          />
        </picture>
      </Show>
    </Show>
  );
}

/** Chat's emoji picker, with the custom emojis for those who may use them. */
function EmojiPicker(props: { base: string; api: SharkfinReactionsAPI; onSelect: (selector: ReactionSelector) => void }) {
  const api = untrack(() => props.api);
  const [assets, setAssets] = createSignal<readonly CustomMediaAsset[]>([]);
  const [custom, setCustom] = createSignal(false);
  /** Every emoji seen, so one picked from an earlier search is known. */
  const seen = new Set<string>();
  let query = '';
  let cursor = '';
  let generation = 0;
  let loadingMore = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => {
    generation++;
    clearTimeout(timer);
  });

  async function load(more: boolean) {
    const gen = more ? generation : ++generation;
    loadingMore = more;
    try {
      const page = await api.customEmojis(query, more ? cursor : '');
      if (gen !== generation) return;
      cursor = page.nextCursor;
      for (const a of page.assets) seen.add(a.id);
      setAssets((prev) => (more ? [...prev, ...page.assets.filter((a) => !prev.some((p) => p.id === a.id))] : page.assets));
      setCustom(true);
    } catch {
      // Without them, or without the right to use them, there are the standard emojis.
    } finally {
      if (gen === generation) loadingMore = false;
    }
  }
  void load(false);

  const entries = createMemo(() => pickerEntries(props.base, assets()));
  const onSelect = listen<CustomEvent<{ value?: string }>>('void-select', (e) => {
    const value = e.detail?.value;
    if (value) props.onSelect(seen.has(value) ? { customEmojiId: value } : value);
  });
  const onSearch = listen<CustomEvent<{ value: string }>>('void-input', (e) => {
    query = e.detail.value.trim();
    clearTimeout(timer);
    timer = setTimeout(() => void load(false), SEARCH_DEBOUNCE_MS);
  });
  const onLoadMore = listen('void-load-more', () => {
    if (cursor && !loadingMore) void load(true);
  });
  return (
    <void-emoji-picker
      size="sm"
      prop:quick={QUICK_REACTIONS}
      prop:custom={entries()}
      manual={custom() || undefined}
      ref={(el: HTMLElement) => {
        onSelect(el);
        onSearch(el);
        onLoadMore(el);
      }}
    />
  );
}

interface Props {
  /** Shared by the item's comments; undefined without Chat. */
  reads: ReactionReads | undefined;
  messageId: number;
  /** The comment's row: once one is in view, the item's reactions are read. */
  row: () => Element | undefined;
}

/**
 * Nothing until the reactions are there, and nothing when Chat is absent or the
 * viewer may not read the message.
 */
export function CommentReactions(props: Props) {
  const reads = untrack(() => props.reads);
  return <Show when={reads}>{(r) => <Reactions reads={untrack(r)} messageId={props.messageId} row={props.row} />}</Show>;
}

function Reactions(props: Props & { reads: ReactionReads }) {
  adoptStyles(CSS);
  const { reads, messageId } = untrack(() => ({ reads: props.reads, messageId: props.messageId }));
  const { base, api } = reads;
  const [groups, setGroups] = createSignal<readonly ReactionGroup[] | undefined>(undefined);
  const [me, setMe] = createSignal('');
  /** Chat let the viewer read, but not react. */
  const [readOnly, setReadOnly] = createSignal(false);
  const [pickerOpen, setPickerOpen] = createSignal(false);

  let gone = false;
  let inView = false;
  let loaded = false;
  let reading = false;
  let changes = 0;
  const changing = new Set<string>();
  let queue: Promise<void> = Promise.resolve();

  /** `wanted`: whether to ask for it even if Chat has no batches. */
  async function read(wanted = () => inView) {
    if (reading || gone) return;
    reading = true;
    const before = changes;
    try {
      const [name, list] = await Promise.all([api.viewer(), reads.list(messageId, wanted)]);
      loaded = true;
      // A change since then has brought newer reactions.
      if (gone || changes !== before) return;
      setMe(name);
      setGroups(list);
    } catch (err) {
      // While Chat is away, what was read before stays.
      if (err instanceof NotReadError) loaded = false;
      else if (isDenied(err)) {
        loaded = true;
        if (!gone) setGroups(undefined);
      }
    } finally {
      reading = false;
    }
  }

  async function change(selector: ReactionSelector, on: boolean) {
    changes++;
    try {
      const list = await api.set(messageId, selector, on);
      if (!gone) setGroups(list);
    } catch (err) {
      if (gone) return;
      // 409: the channel is archived.
      if (err instanceof SharkfinAPIError && (err.status === 403 || err.status === 409)) setReadOnly(true);
      // Show what Chat has, or nothing if the viewer lost access.
      reading = false;
      await read(() => true);
    }
  }

  /** One change at a time, so that the last answer is the latest. */
  function react(selector: ReactionSelector) {
    const key = reactionKey(selector);
    if (changing.has(key) || untrack(readOnly)) return;
    const mine = untrack(groups)?.some((g) => {
      const s = groupSelector(g);
      return s !== undefined && reactionKey(s) === key && g.users.includes(untrack(me));
    });
    changing.add(key);
    queue = queue.then(() => change(selector, !mine)).finally(() => changing.delete(key));
  }

  const self: ReactionRow = { inView: () => inView, loaded: () => loaded, read: () => void read() };
  const leave = reads.join(self);
  let observer: IntersectionObserver | undefined;
  onSettled(() => {
    const row = props.row();
    if (!row || typeof IntersectionObserver !== 'function') {
      inView = true;
      reads.show(self);
    } else {
      observer = new IntersectionObserver((entries) => {
        inView = entries[entries.length - 1]!.isIntersecting;
        if (inView) reads.show(self);
      });
      observer.observe(row);
    }
  });
  onCleanup(() => {
    gone = true;
    observer?.disconnect();
    leave();
  });

  /** Hidden emojis have neither an ID nor a name of their own, only a place. */
  const pills = createMemo(() =>
    (groups() ?? []).map((group, i) => {
      const selector = groupSelector(group);
      return { key: selector === undefined ? `hidden:${i}` : reactionKey(selector), group };
    })
  );

  const Pill = (p: { group: ReactionGroup }) => {
    const pressed = () => p.group.users.includes(me());
    const people = () => formatReactors(p.group.users);
    // A retired emoji can only be taken back, and a hidden one has no ID to name it by.
    const canToggle = () => !readOnly() && groupSelector(p.group) !== undefined && (!p.group.customEmoji?.retired || pressed());
    return (
      <void-tooltip side="top" align="center">
        <void-tooltip-trigger>
          <void-reaction
            size="sm"
            style={thumbSized()}
            value={p.group.customEmojiId || p.group.emoji}
            count={p.group.count}
            pressed={pressed() || undefined}
            disabled={!canToggle() || undefined}
            label={people() ? `${p.group.emoji} reacted by ${people()}` : p.group.emoji}
            ref={listen('void-change', (e: Event) => {
              // Chat's answer decides what is pressed.
              e.preventDefault();
              const selector = groupSelector(p.group);
              if (canToggle() && selector !== undefined) react(selector);
            })}
          >
            <Show when={p.group.customEmoji} fallback={p.group.emoji}>
              {(picture) => <CustomEmoji base={base} picture={picture()} fallbackName={p.group.emoji.replace(/^:|:$/g, '')} />}
            </Show>
          </void-reaction>
        </void-tooltip-trigger>
        <void-tooltip-content>{people()}</void-tooltip-content>
      </void-tooltip>
    );
  };

  const onOpen = listen('void-open', (e: Event) => {
    setPickerOpen(true);
    const popover = e.currentTarget as HTMLElement;
    // The picker is only made now.
    requestAnimationFrame(() => popover.querySelector<HTMLElement>('void-emoji-picker input[type="search"]')?.focus({ preventScroll: true }));
  });
  const onClose = listen('void-close', () => setPickerOpen(false));

  return (
    <Show when={groups() && (groups()!.length > 0 || !readOnly())}>
      <void-reaction-bar data-comment-reactions={messageId}>
        <For each={pills()} keyed={(p) => p.key}>
          {(p) => <Pill group={p().group} />}
        </For>
        <Show when={!readOnly()}>
          <void-popover
            side="top"
            align="start"
            close-on-select
            ref={(el: HTMLElement) => {
              onOpen(el);
              onClose(el);
            }}
          >
            <void-popover-trigger>
              <button type="button" class="flow-react-add" aria-label="Add reaction" title="Add reaction" data-action="add-reaction">
                {/* Tabler "mood-plus" */}
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d="M20.985 12.528a9 9 0 1 0 -8.45 8.456" />
                  <path d="M16 19h6" />
                  <path d="M19 16v6" />
                  <path d="M9 10h.01" />
                  <path d="M15 10h.01" />
                  <path d="M9.5 15c.658 .64 1.56 1 2.5 1s1.842 -.36 2.5 -1" />
                </svg>
              </button>
            </void-popover-trigger>
            <void-popover-content>
              <Show when={pickerOpen()}>
                <EmojiPicker base={base} api={api} onSelect={react} />
              </Show>
            </void-popover-content>
          </void-popover>
        </Show>
      </void-reaction-bar>
    </Show>
  );
}
