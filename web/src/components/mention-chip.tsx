// SPDX-License-Identifier: Apache-2.0
// An "@name" in text: the chip, and the card it opens. The look is that of
// Chat's `.sf-mention`, until Voidable has a shared one (wi_006143ef).
import { createSignal, createUniqueId, onCleanup, Show } from 'solid-js';
import { adoptStyles } from '../lib/adopt-styles';
import { listen } from '../lib/events';
import { loadViewer, lookupMention, viewerName, type MentionProfile } from '../lib/sharkfin-presence';
import { MentionProfileCard } from './mention-profile-card';

const CSS = `
.flow-mention {
  display: inline-flex;
  align-items: center;
  max-inline-size: 100%;
  padding: 0 5px;
  border: 1px solid color-mix(in srgb, var(--void-color-highlight, var(--void-color-accent)) 45%, transparent);
  border-radius: var(--void-radius-sm, 4px);
  background: color-mix(in srgb, var(--void-color-highlight, var(--void-color-accent)) var(--void-tone-tint, 8%), var(--void-color-page, var(--void-color-bg)));
  color: var(--void-color-highlight, var(--void-color-accent));
  font-weight: 600;
  line-height: 1.35;
  overflow-wrap: anywhere;
  cursor: default;
}
.flow-mention--self {
  border-color: var(--void-color-warning, var(--void-color-highlight, var(--void-color-accent)));
  background: var(--void-color-warning, var(--void-color-highlight, var(--void-color-accent)));
  color: var(--void-color-text-on-accent);
}
.flow-mention:focus-visible {
  outline: 2px solid var(--void-color-accent);
  outline-offset: 2px;
}
/* A flex item would be copied as a line of its own. */
.flow-mention-card {
  display: inline;
}
/* One width in every state, so the card only ever grows away from the name. */
.flow-mention-card > void-hover-card-content {
  inline-size: 20rem;
  -webkit-user-select: none;
  user-select: none;
}
/* Prose spaces the elements of a list item; a name there is part of a line. */
void-prose .flow-mention-card,
void-prose .flow-mention-card .flow-mention {
  margin-block: 0;
}
`;

/** Height of the tallest card. Below this much room, it opens above the name. */
const CARD_ROOM = 240;

export function MentionChip(props: { name: string }) {
  adoptStyles(CSS);
  void loadViewer();
  const id = createUniqueId();
  const [open, setOpen] = createSignal(false);
  const [profile, setProfile] = createSignal<MentionProfile | undefined>();
  let card: (HTMLElement & { open?: boolean; side?: string }) | undefined;
  let chip: HTMLElement | undefined;
  let request: AbortController | undefined;

  // A press elsewhere closes it: after a tap there is no pointer that leaves.
  const onPress = (e: Event) => {
    if (card && !e.composedPath().includes(card)) card.open = false;
  };

  function stop() {
    request?.abort();
    request = undefined;
    document.removeEventListener('pointerdown', onPress, true);
  }
  onCleanup(stop);

  /** Picks the side before the card opens: changing it while it grows would move it off the pointer. */
  function place() {
    if (!card || !chip || open()) return;
    const r = chip.getBoundingClientRect();
    card.side = window.innerHeight - r.bottom < CARD_ROOM && r.top > window.innerHeight - r.bottom ? 'top' : 'bottom';
  }

  async function opened() {
    stop();
    const mine = (request = new AbortController());
    document.addEventListener('pointerdown', onPress, true);
    setProfile(undefined);
    setOpen(true);
    const found = await lookupMention(props.name, mine.signal);
    if (request === mine) setProfile(found);
  }

  function closed() {
    stop();
    setOpen(false);
  }

  return (
    <void-hover-card
      class="flow-mention-card"
      side="bottom"
      align="start"
      ref={[
        (el: HTMLElement) => {
          card = el;
        },
        listen('void-open', () => void opened()),
        listen('void-close', closed),
      ]}
    >
      <void-hover-card-trigger>
        <span
          class={viewerName() === props.name ? 'flow-mention flow-mention--self' : 'flow-mention'}
          data-mention={props.name}
          tabindex="0"
          aria-describedby={open() ? id : undefined}
          ref={[
            (el: HTMLElement) => {
              chip = el;
            },
            listen('pointerenter', place),
            listen('focusin', place),
            // A tap doesn't hover or focus everywhere (Safari on a phone).
            listen('click', () => {
              place();
              if (card) card.open = true;
            }),
          ]}
        >
          @{props.name}
        </span>
      </void-hover-card-trigger>
      <void-hover-card-content>
        {/* Only while open: a long thread has many names. */}
        <Show when={open()}>
          <div id={id} aria-live="polite">
            <MentionProfileCard name={props.name} profile={profile()} />
          </div>
        </Show>
      </void-hover-card-content>
    </void-hover-card>
  );
}
