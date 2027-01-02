// SPDX-License-Identifier: Apache-2.0
// Media gallery of a work item: video/audio in <void-player>, pictures in
// <void-image> (one lightbox gallery per item, keyboard-navigable), and every
// other file as a <void-file-chip> download. Signed URLs are refreshed in
// place on `void-expire`, so a playing video keeps its position.
import { createSignal, For, onCleanup, Show, untrack } from 'solid-js';
import { getAPIBase } from '../client';
import { formatDateTime } from '../lib/datetime';
import { listen } from '../lib/events';
import { formatBytes, formatTimestamp, mediaKind, resolveFlowUrl } from '../lib/media';
import type { Attachment } from '../stores/media';
import { OverflowMenu } from './primitives/overflow-menu';

/** Tracks the item's players so comments can seek and the composer can capture times. */
export interface MediaController {
  register(id: string, el: HTMLMediaElement): void;
  unregister(id: string, el?: HTMLMediaElement): void;
  get(id: string): HTMLMediaElement | undefined;
  /** The player last played, else the first one in gallery order. */
  current(): { id: string; el: HTMLMediaElement } | undefined;
  /** Seeks the current player to `seconds` and scrolls it into view; false without a player. */
  seek(seconds: number): boolean;
}

export function createMediaController(order: () => readonly string[]): MediaController {
  const players = new Map<string, HTMLMediaElement>();
  let active: string | undefined;
  const ctl: MediaController = {
    register(id, el) {
      players.set(id, el);
      el.addEventListener('play', () => (active = id));
    },
    unregister(id, el) {
      if (el && players.get(id) !== el) return;
      players.delete(id);
      if (active === id) active = undefined;
    },
    get: (id) => players.get(id),
    current() {
      if (active && players.has(active)) return { id: active, el: players.get(active)! };
      for (const id of order()) {
        const el = players.get(id);
        if (el) return { id, el };
      }
      return undefined;
    },
    seek(seconds) {
      const cur = ctl.current();
      if (!cur) return false;
      cur.el.currentTime = seconds;
      const frame = cur.el.closest('void-player') ?? cur.el;
      frame.scrollIntoView?.({ block: 'nearest', behavior: 'smooth' });
      return true;
    },
  };
  return ctl;
}

export const sourceColor = (source: string) => (source === 'nexus' ? 'info' : source === 'sharkfin' ? 'notice' : 'default');
/** The display name of the app that an attachment came from. */
const sourceLabel = (source: string) => (source === 'nexus' ? 'Compute' : source === 'sharkfin' ? 'Chat' : source);

interface GalleryProps {
  itemId: string;
  attachments: readonly Attachment[];
  controller: MediaController;
  /** Asks for fresh signed URLs of these attachments (void-expire). */
  onExpire: (id: string) => void;
  /** Inserts a captured `MM:SS` into the composer. */
  onCapture?: (timestamp: string) => void;
  onDelete?: (id: string) => Promise<void>;
  disabled?: boolean;
  /** Pictures to look at: each fills its card, with only its name below. */
  pictures?: boolean;
}

export function MediaGallery(props: GalleryProps) {
  const [confirming, setConfirming] = createSignal<string | null>(null);
  const [deleting, setDeleting] = createSignal<string | null>(null);
  const group = () => `wi-${props.itemId}`;
  const media = () => props.attachments.filter((a) => mediaKind(a.content_type) !== 'file');
  const files = () => props.attachments.filter((a) => mediaKind(a.content_type) === 'file');
  const url = (u: string | undefined) => resolveFlowUrl(getAPIBase(), u);

  async function remove(id: string) {
    if (!props.onDelete) return;
    setDeleting(id);
    try {
      await props.onDelete(id);
    } finally {
      setDeleting(null);
      setConfirming(null);
    }
  }

  /** The menu of a file; "Delete" in it asks first, below the file. */
  function FileMenu(p: { id: string; name: string }) {
    return (
      <Show when={props.onDelete && confirming() !== p.id}>
        <OverflowMenu
          size="sm"
          label={`More actions for ${p.name}`}
          disabled={props.disabled || !!deleting()}
          actions={[{ id: 'delete-attachment', label: 'Delete', destructive: true, onSelect: () => setConfirming(p.id) }]}
        />
      </Show>
    );
  }

  function DeleteQuestion(p: { id: string }) {
    // The menu that had the focus is gone: go on at the safe answer.
    const focus = (el: HTMLElement) => void requestAnimationFrame(() => el.focus());
    return (
      <Show when={props.onDelete && confirming() === p.id}>
        <void-actions role="group" aria-label="Delete this file?" data-delete-question="">
          <span>Delete this file?</span>
          {/* Together, so a narrow card does not put them on two lines. */}
          <void-actions>
            <void-button size="sm" variant="outline" data-action="cancel-delete-attachment" disabled={!!deleting()} ref={focus} onClick={() => setConfirming(null)}>
              Cancel
            </void-button>
            <void-button size="sm" variant="filled" color="error" data-action="confirm-delete-attachment" disabled={!!deleting()} onClick={() => void remove(p.id)}>
              {deleting() === p.id ? 'Deleting…' : 'Delete'}
            </void-button>
          </void-actions>
        </void-actions>
      </Show>
    );
  }

  /** Where a file came from, unless somebody just uploaded it. */
  const origin = (a: Attachment) => (
    <Show when={a.source !== 'upload'}>
      <void-badge size="sm" variant="outline" color={sourceColor(a.source)} data-source={a.source}>
        {sourceLabel(a.source)}
      </void-badge>
    </Show>
  );

  return (
    <Show when={props.attachments.length > 0} fallback={<span data-void-type="caption">No attachments yet.</span>}>
      <void-stack gap="inside" data-gallery={group()}>
        <Show when={media().length > 0}>
          <void-card-grid style={{ '--void-card-grid-min': '14rem' }}>
            <For each={media()} keyed={(a) => a.id}>
              {(a) => {
                // Keyed by id: the id and the media type of a row never change.
                const { id, content_type } = untrack(a);
                const kind = mediaKind(content_type);
                onCleanup(() => props.controller.unregister(id));
                return (
                  <void-card variant="bordered" padding={props.pictures ? 'none' : undefined} data-picture={props.pictures ? '' : undefined} data-attachment={a().id} data-kind={kind}>
                    <void-card-body>
                      <void-stack gap="tight">
                        <Show when={kind === 'image'}>
                          <void-image
                            lightbox
                            lightbox-group={group()}
                            expires={a().url_expires_at || undefined}
                            download-src={url(a().download_url) || undefined}
                            ref={listen('void-expire', () => props.onExpire(a().id))}
                          >
                            <img src={url(a().url)} alt={a().filename} loading="lazy" />
                            <void-image-header>
                              {a().filename} · <time datetime={a().created_at}>{formatDateTime(a().created_at)}</time>
                            </void-image-header>
                          </void-image>
                        </Show>
                        <Show when={kind === 'video' || kind === 'audio'}>
                          <void-player
                            lightbox-group={kind === 'video' ? group() : undefined}
                            fullscreen="lightbox"
                            media-session
                            label={a().filename}
                            expires={a().url_expires_at || undefined}
                            download-src={url(a().download_url) || undefined}
                            ref={listen('void-expire', () => props.onExpire(a().id))}
                          >
                            <Show
                              when={kind === 'video'}
                              fallback={
                                <audio
                                  controls
                                  preload="metadata"
                                  src={url(a().url)}
                                  aria-label={a().filename}
                                  ref={(el: HTMLAudioElement) => props.controller.register(id, el)}
                                ></audio>
                              }
                            >
                              <video
                                controls
                                preload="metadata"
                                src={url(a().url)}
                                aria-label={a().filename}
                                ref={(el: HTMLVideoElement) => props.controller.register(id, el)}
                              ></video>
                            </Show>
                            <void-player-header>
                              {a().filename} · <time datetime={a().created_at}>{formatDateTime(a().created_at)}</time>
                            </void-player-header>
                          </void-player>
                        </Show>
                        {/* The text has a maximum width: on a wider card, the space goes before the menu. */}
                        <void-actions
                          data-file-row=""
                          style={{ 'inline-size': '100%', 'justify-content': 'space-between', 'flex-wrap': 'nowrap', 'align-items': props.pictures ? 'center' : 'start' }}
                        >
                          <void-row-text style={{ flex: '1', 'min-inline-size': '0', 'overflow-wrap': 'anywhere' }}>
                            <span data-filename="">{a().filename}</span>
                            <Show when={!props.pictures}><span data-void-type="caption">{origin(a())} {formatBytes(a().size_bytes)}</span></Show>
                          </void-row-text>
                          <FileMenu id={a().id} name={a().filename} />
                        </void-actions>
                        <Show when={(kind === 'video' || kind === 'audio') && props.onCapture}>
                          <void-actions>
                            <void-button
                              size="sm"
                              variant="outline"
                              data-action="capture-timestamp"
                              title="Insert the current playback time into your comment"
                              onClick={() => {
                                props.onCapture!(formatTimestamp(props.controller.get(id)?.currentTime ?? 0));
                              }}
                            >
                              Capture timestamp
                            </void-button>
                          </void-actions>
                        </Show>
                        <DeleteQuestion id={a().id} />
                      </void-stack>
                    </void-card-body>
                  </void-card>
                );
              }}
            </For>
          </void-card-grid>
        </Show>
        <Show when={files().length > 0}>
          <void-rows>
            <For each={files()} keyed={(a) => a.id}>
              {(a) => (
                <void-row data-attachment={a().id} data-kind="file">
                  <void-file-chip
                    value={a().id}
                    name={a().filename}
                    bytes={a().size_bytes}
                    type={a().content_type}
                    href={url(a().download_url || a().url) || undefined}
                    expires={a().url_expires_at || undefined}
                    ref={listen('void-expire', () => props.onExpire(a().id))}
                  ></void-file-chip>
                  <void-actions>
                    {origin(a())}
                    <FileMenu id={a().id} name={a().filename} />
                    <DeleteQuestion id={a().id} />
                  </void-actions>
                </void-row>
              )}
            </For>
          </void-rows>
        </Show>
      </void-stack>
    </Show>
  );
}
