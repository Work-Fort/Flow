// SPDX-License-Identifier: Apache-2.0
// Media, discussion and history of one work item, shared by the action
// drawer and the full detail page: the media gallery, one chronological
// activity timeline (comments, approvals, transitions) and the discussion &
// media composer.
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { getAPIBase } from '../client';
import { formatDateTime } from '../lib/datetime';
import { errorText } from '../lib/errors';
import { eventChecked, eventValue, listen } from '../lib/events';
import { initials, insertToken, isPlayable, mediaKind, mentionQuery, resolveFlowUrl, splitTimestamps, urlExpiringSoon } from '../lib/media';
import type { toneColor } from '../lib/step-tone';
import { buildTimeline, openSharkfin, sharkfinLabel, type TimelineEntry } from '../lib/timeline';
import { createResource } from '../lib/resource';
import { reactionMessage } from '../lib/sharkfin-reactions';
import { approvalsAPI, commentsAPI, mediaAPI, type Attachment, type Comment, type SharkfinLink } from '../stores/media';
import { findPrincipal, principalName, type Principal, type PrincipalDirectory } from '../stores/principals';
import { workItemsAPI, type WorkItemHistoryEntry } from '../stores/work-items';
import { CommentReactions } from './comment-reactions';
import { Markdown } from './markdown';
import { OverflowMenu } from './primitives/overflow-menu';
import { createMediaController, MediaGallery, type MediaController } from './media-gallery';

/** "Open in Sharkfin" for an item with a linked Sharkfin message. */
export function SharkfinButton(props: { link: SharkfinLink | undefined | null; size?: 'sm' | 'md' }) {
  return (
    <Show when={props.link}>
      <void-button
        size={props.size ?? 'sm'}
        variant="outline"
        color="notice"
        data-action="open-sharkfin"
        data-route={props.link!.url}
        title={`Open ${sharkfinLabel(props.link!)} in Chat`}
        onClick={() => openSharkfin(props.link!)}
      >
        Open in Chat <span data-void-type="caption">{sharkfinLabel(props.link!)}</span>
      </void-button>
    </Show>
  );
}

/** Text with `MM:SS` / `H:MM:SS` tokens as seek buttons (when there is a player). */
export function TimestampText(props: { text: string; onSeek?: (seconds: number) => void }) {
  const parts = createMemo(() => splitTimestamps(props.text));
  return (
    <For each={parts()} keyed={false}>
      {(p) => (
        <>
          {(() => {
            const seg = p();
            return 'seconds' in seg && props.onSeek ? (
              <a
                href={`#t=${seg.seconds}`}
                role="button"
                data-timestamp={seg.seconds}
                title={`Play from ${seg.text}`}
                onClick={(e: MouseEvent) => {
                  e.preventDefault();
                  props.onSeek!(seg.seconds);
                }}
              >
                {seg.text}
              </a>
            ) : (
              seg.text
            );
          })()}
        </>
      )}
    </For>
  );
}

interface PendingUpload {
  key: string;
  file: File;
  status: 'uploading' | 'done' | 'error';
  attachment?: Attachment;
  error?: string;
  thumbnail?: string;
}

interface Props {
  itemId: string;
  /** Changes when the item moves or is approved: history and approvals reload. */
  version: string;
  directory: PrincipalDirectory | undefined;
  stepName: (id: string) => string;
  /** Colour of a step's dot, as on every other screen. */
  stepColor: (id: string) => ReturnType<typeof toneColor>;
  /** Drawer: tighter headings. */
  compact?: boolean;
  /** The caller may not comment: no composer, edit or delete. */
  readOnly?: boolean;
  /** The caller may not change the item: no deleting its files. */
  keepFiles?: boolean;
}

let uploadSeq = 0;

export function WorkItemActivity(props: Props) {
  const [attachments, { mutate: setAttachments }] = createResource(() => props.itemId, (id) => mediaAPI.list(id));
  const [comments, { mutate: setComments }] = createResource(() => props.itemId, (id) => commentsAPI.list(id));
  const versioned = () => ({ id: props.itemId, v: props.version });
  const [approvals] = createResource(versioned, async (s) => (await approvalsAPI.list(s.id).catch(() => [])) ?? []);
  const [history] = createResource(
    versioned,
    async (s): Promise<WorkItemHistoryEntry[]> => (await workItemsAPI.history(s.id).catch(() => [])) ?? []
  );

  const order = () => (attachments() ?? []).map((a) => a.id);
  const controller: MediaController = createMediaController(order);
  const playable = () => (attachments() ?? []).some(isPlayable);
  const timeline = createMemo(() => buildTimeline(comments(), approvals(), history()));

  // --- signed URL refresh ---
  let pending = new Set<string>();
  let scheduled = false;
  const [refreshError, setRefreshError] = createSignal('');

  async function refreshUrls(ids: string[]) {
    const itemId = props.itemId;
    try {
      const [inline, download] = await Promise.all([mediaAPI.urls(itemId, ids, 'inline'), mediaAPI.urls(itemId, ids, 'attachment')]);
      if (itemId !== props.itemId) return;
      const fresh = (a: Attachment): Attachment => {
        const i = inline?.urls?.[a.id];
        const d = download?.urls?.[a.id];
        if (!i && !d) return a;
        return { ...a, url: i?.url ?? a.url, download_url: d?.url ?? a.download_url, url_expires_at: i?.url_expires_at ?? d?.url_expires_at ?? a.url_expires_at };
      };
      setAttachments((list) => list?.map(fresh));
      setComments((list) => list?.map((c) => (c.attachments?.length ? { ...c, attachments: c.attachments.map(fresh) } : c)));
      setRefreshError('');
    } catch (err) {
      setRefreshError(`Could not refresh media links: ${errorText(err)}`);
    }
  }

  /** Coalesces the `void-expire` of several players into one refresh. */
  function expire(id: string) {
    pending.add(id);
    if (scheduled) return;
    scheduled = true;
    queueMicrotask(() => {
      const ids = [...pending];
      pending = new Set();
      scheduled = false;
      void refreshUrls(ids);
    });
  }

  // Links that were already (nearly) expired when the list loaded.
  createEffect(
    () => attachments(),
    (list) => {
      for (const a of list ?? []) if (urlExpiringSoon(a.url_expires_at)) expire(a.id);
    }
  );

  async function deleteAttachment(id: string) {
    try {
      await mediaAPI.remove(props.itemId, id);
      setAttachments((list) => list?.filter((a) => a.id !== id));
      setUploads((u) => u.filter((p) => p.attachment?.id !== id));
    } catch (err) {
      setError(errorText(err));
    }
  }

  // --- composer ---
  const [draft, setDraft] = createSignal('');
  const [caret, setCaret] = createSignal<number | undefined>(undefined);
  const [kind, setKind] = createSignal<'comment' | 'review'>('comment');
  const [notify, setNotify] = createSignal(true);
  const [uploads, setUploads] = createSignal<PendingUpload[]>([]);
  const [sending, setSending] = createSignal(false);
  const [error, setError] = createSignal('');
  const [notice, setNotice] = createSignal('');
  const [me, setMe] = createSignal<string | undefined>(undefined);
  let composer: (HTMLElement & { value?: string; selectionStart?: number; replaceRange?: (s: number, e: number, t: string, m?: string) => void }) | undefined;

  createEffect(
    () => props.itemId,
    () => {
      setDraft('');
      setCaret(undefined);
      setUploads([]);
      setError('');
      setNotice('');
      setKind('comment');
      setNotify(true);
    }
  );

  const ready = () => uploads().filter((u) => u.status === 'done' && u.attachment);
  const uploading = () => uploads().some((u) => u.status === 'uploading');
  const canSend = () => !sending() && !uploading() && (draft().trim() !== '' || ready().length > 0);

  function insertTimestamp(ts: string) {
    const { text, caret: at } = insertToken(untrack(draft), ts, untrack(caret));
    setDraft(text);
    setCaret(at);
    if (composer) {
      composer.value = text;
      try {
        composer.selectionStart = at;
      } catch {
        /* not upgraded */
      }
      composer.focus?.();
    }
  }

  async function upload(entry: PendingUpload) {
    setUploads((u) => u.map((p) => (p.key === entry.key ? { ...p, status: 'uploading', error: undefined } : p)));
    try {
      const att = await mediaAPI.upload(props.itemId, entry.file);
      setUploads((u) => u.map((p) => (p.key === entry.key ? { ...p, status: 'done', attachment: att } : p)));
      setAttachments((list) => [...(list ?? []).filter((a) => a.id !== att.id), att]);
    } catch (err) {
      setUploads((u) => u.map((p) => (p.key === entry.key ? { ...p, status: 'error', error: errorText(err) || 'Upload failed' } : p)));
    }
  }

  function addFiles(files: readonly File[]) {
    const added: PendingUpload[] = files.map((file) => ({
      key: `up_${++uploadSeq}`,
      file,
      status: 'uploading',
      thumbnail: mediaKind(file.type) === 'image' && typeof URL.createObjectURL === 'function' ? URL.createObjectURL(file) : undefined,
    }));
    setUploads((u) => [...u, ...added]);
    for (const e of added) void upload(e);
  }

  function removeUpload(key: string) {
    const p = untrack(uploads).find((u) => u.key === key);
    if (p?.thumbnail) URL.revokeObjectURL?.(p.thumbnail);
    setUploads((u) => u.filter((x) => x.key !== key));
  }

  // The submit button fires both its click and the composer's void-submit.
  let inFlight = false;
  async function send() {
    if (inFlight || !untrack(canSend)) return;
    inFlight = true;
    setSending(true);
    setError('');
    setNotice('');
    try {
      const c = await commentsAPI.create(props.itemId, {
        body: untrack(draft).trim() || undefined,
        attachment_ids: untrack(ready).map((u) => u.attachment!.id),
        kind: untrack(kind),
        notify_sharkfin: untrack(notify),
      });
      setComments((list) => [...(list ?? []), c]);
      setMe(c.author_principal || undefined);
      if (c.sharkfin_notice?.error) setNotice(`Chat notice failed: ${c.sharkfin_notice.error}`);
      else if (c.sharkfin_notice?.channel) setNotice(`Posted to #${c.sharkfin_notice.channel.replace(/^#/, '')}`);
      for (const u of untrack(uploads)) if (u.thumbnail) URL.revokeObjectURL?.(u.thumbnail);
      setDraft('');
      setCaret(undefined);
      setUploads([]);
      setKind('comment');
      if (composer) composer.value = '';
    } catch (err) {
      setError(errorText(err));
    } finally {
      inFlight = false;
      setSending(false);
    }
  }

  // --- @mentions ---
  const mention = createMemo(() => mentionQuery(draft(), caret() ?? draft().length));
  const suggestions = createMemo((): Principal[] => {
    const m = mention();
    if (!m) return [];
    const q = m.query.toLowerCase();
    return (props.directory?.principals ?? [])
      .filter((p) => p.enabled !== false && p.username)
      .filter((p) => !q || p.username.toLowerCase().includes(q) || (p.display_name ?? '').toLowerCase().includes(q))
      .slice(0, 8);
  });

  function pickMention(username: string) {
    const m = untrack(mention);
    if (!m) return;
    const text = untrack(draft);
    const end = m.start + 1 + m.query.length;
    const next = `${text.slice(0, m.start)}@${username} ${text.slice(end)}`;
    const at = m.start + username.length + 2;
    setDraft(next);
    setCaret(at);
    if (composer) composer.value = next;
  }

  // --- comment edit / delete ---
  const [editing, setEditing] = createSignal<string | null>(null);
  const [editText, setEditText] = createSignal('');
  const [rowBusy, setRowBusy] = createSignal<string | null>(null);
  const [confirmDelete, setConfirmDelete] = createSignal<string | null>(null);

  const replaceComment = (c: Comment) => setComments((list) => list?.map((x) => (x.id === c.id ? { ...x, ...c } : x)));

  async function saveEdit(id: string) {
    setRowBusy(id);
    setError('');
    try {
      replaceComment(await commentsAPI.update(props.itemId, id, { body: untrack(editText) }));
      setEditing(null);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setRowBusy(null);
    }
  }

  async function deleteComment(id: string) {
    setRowBusy(id);
    setError('');
    try {
      const c = await commentsAPI.remove(props.itemId, id);
      replaceComment(c ? { ...c, deleted: true, body: '' } : ({ id, deleted: true, body: '' } as Comment));
    } catch (err) {
      setError(errorText(err));
    } finally {
      setRowBusy(null);
      setConfirmDelete(null);
    }
  }

  const author = (c: Comment) => {
    const p = findPrincipal(props.directory?.principals, c.author_principal);
    const name = p ? principalName(p) : c.author_principal || 'Unknown';
    // The client chose the display name, so it never hides the real author.
    const shown = c.author_display_name;
    return shown && shown !== name && shown !== c.author_principal ? `${shown} (${c.author_principal || name})` : name;
  };
  const who = (principal: string) => {
    const p = findPrincipal(props.directory?.principals, principal);
    return p ? principalName(p) : principal;
  };
  const seek = (s: number) => void controller.seek(s);
  const url = (u: string | undefined) => resolveFlowUrl(getAPIBase(), u);

  const commentAttachments = (c: Comment): Attachment[] => {
    if (c.attachments?.length) return c.attachments;
    const byId = new Map((attachments() ?? []).map((a) => [a.id, a]));
    return (c.attachment_ids ?? []).map((id) => byId.get(id)).filter((a): a is Attachment => !!a);
  };

  const Heading = (p: { children: string }) => (props.compact ? <h3>{p.children}</h3> : <void-section-head><h2>{p.children}</h2></void-section-head>);

  function CommentEntry(p: { c: Comment }) {
    const c = () => p.c;
    let row: HTMLElement | undefined;
    const canEdit = () => !props.readOnly && !c().deleted && c().kind !== 'system' && (!me() || me() === c().author_principal);
    const canDelete = () => !props.readOnly && !c().deleted && c().kind !== 'system';
    return (
      <void-row data-timeline="comment" data-comment={c().id} data-comment-kind={c().kind} data-deleted={c().deleted ? '' : undefined} ref={(el: HTMLElement) => (row = el)}>
        <void-stack gap="tight" style={{ flex: '1', 'min-inline-size': '0' }}>
          <void-actions>
            <void-avatar size="sm" initials={initials(author(c()))} alt={author(c())}></void-avatar>
            <void-row-text style={{ flex: '1', 'max-inline-size': 'none' }}>
              <span>
                <strong data-author="">{author(c())}</strong>
                <Show when={c().kind !== 'comment'}>
                  {' '}
                  <void-badge size="sm" color={c().kind === 'review' ? 'notice' : 'info'} data-kind-badge="">
                    {c().kind}
                  </void-badge>
                </Show>
              </span>
              <span data-void-type="caption">
                <time datetime={c().created_at} title={c().created_at}>{formatDateTime(c().created_at)}</time>
                <Show when={c().edited_at && !c().deleted}>
                  {' '}
                  <span data-edited="" title={c().edited_at}>(edited)</span>
                </Show>
              </span>
            </void-row-text>
            <Show when={editing() !== c().id && confirmDelete() !== c().id}>
              <OverflowMenu
                size="sm"
                actions={[
                  ...(canEdit()
                    ? [{
                        id: 'edit-comment',
                        label: 'Edit',
                        disabled: !!rowBusy(),
                        onSelect: () => {
                          setEditText(c().body);
                          setEditing(c().id);
                        },
                      }]
                    : []),
                  ...(canDelete()
                    ? [{ id: 'delete-comment', label: 'Delete', destructive: true, disabled: !!rowBusy(), onSelect: () => setConfirmDelete(c().id) }]
                    : []),
                ]}
              />
            </Show>
            <Show when={confirmDelete() === c().id}>
              <void-button size="sm" variant="filled" color="error" data-action="confirm-delete-comment" disabled={!!rowBusy()} onClick={() => void deleteComment(c().id)}>
                Confirm delete
              </void-button>
              <void-button size="sm" variant="outline" data-action="cancel-delete-comment" disabled={!!rowBusy()} onClick={() => setConfirmDelete(null)}>
                Cancel
              </void-button>
            </Show>
          </void-actions>
          <Show
            when={!c().deleted}
            fallback={
              <span data-void-type="caption" data-deleted-placeholder="">
                [deleted]
              </span>
            }
          >
            <Show
              when={editing() === c().id}
              fallback={
                <Show when={c().body}>
                  <div data-comment-body="">
                    <Markdown text={c().body} compact renderText={(t) => <TimestampText text={t} onSeek={playable() ? seek : undefined} />} />
                  </div>
                </Show>
              }
            >
              <void-stack gap="tight">
                <void-textarea
                  name="edit-comment"
                  rows={2}
                  autosize
                  value={editText()}
                  disabled={!!rowBusy()}
                  ref={listen('void-input', (e: Event) => setEditText(eventValue(e)))}
                ></void-textarea>
                <void-actions>
                  <void-button size="sm" variant="filled" data-action="save-comment" disabled={!!rowBusy()} onClick={() => void saveEdit(c().id)}>
                    Save
                  </void-button>
                  <void-button size="sm" variant="outline" data-action="cancel-edit" disabled={!!rowBusy()} onClick={() => setEditing(null)}>
                    Cancel
                  </void-button>
                </void-actions>
              </void-stack>
            </Show>
            <Show when={commentAttachments(c()).length > 0}>
              <void-actions data-comment-attachments="">
                <For each={commentAttachments(c())}>
                  {(a) =>
                    mediaKind(a.content_type) === 'image' ? (
                      <void-image
                        lightbox
                        lightbox-group={`cmt-${c().id}`}
                        expires={a.url_expires_at || undefined}
                        download-src={url(a.download_url) || undefined}
                        data-comment-attachment={a.id}
                        ref={listen('void-expire', () => expire(a.id))}
                      >
                        <img src={url(a.url)} alt={a.filename} loading="lazy" height="96" />
                      </void-image>
                    ) : (
                      <void-file-chip
                        value={a.id}
                        name={a.filename}
                        bytes={a.size_bytes}
                        type={a.content_type}
                        href={url(a.download_url || a.url) || undefined}
                        expires={a.url_expires_at || undefined}
                        data-comment-attachment={a.id}
                        ref={listen('void-expire', () => expire(a.id))}
                      ></void-file-chip>
                    )
                  }
                </For>
              </void-actions>
            </Show>
            <Show when={reactionMessage(c())}>{(id) => <CommentReactions messageId={untrack(id)} row={() => row} />}</Show>
          </Show>
        </void-stack>
      </void-row>
    );
  }

  function SystemEntry(p: { e: TimelineEntry }) {
    const e = p.e;
    if (e.kind === 'transition') {
      const t = e.transition;
      return (
        <void-row data-timeline="transition">
          <void-row-text>
            <span>
              <void-state color={props.stepColor(t.from_step_id)}>{props.stepName(t.from_step_id)}</void-state> → <void-state color={props.stepColor(t.to_step_id)}>{props.stepName(t.to_step_id)}</void-state>
            </span>
            <span data-void-type="caption">
              {who(t.triggered_by)}
              {t.on_behalf_of ? ` (on behalf of ${who(t.on_behalf_of)})` : ''}
              {t.reason ? `: ${t.reason}` : ''}
            </span>
            <Show when={t.report}>
              {(r) => (
                <div data-timeline="transition-report">
                  <Markdown text={r()} compact />
                </div>
              )}
            </Show>
          </void-row-text>
          <span data-void-type="caption">
            <time datetime={t.timestamp} title={t.timestamp}>{formatDateTime(t.timestamp)}</time>
          </span>
        </void-row>
      );
    }
    if (e.kind === 'approval') {
      const a = e.approval;
      const ok = /approv/i.test(a.decision);
      return (
        <void-row data-timeline="approval">
          <void-row-text>
            <span>
              <void-badge size="sm" color={ok ? 'success' : 'error'}>{a.decision}</void-badge> {props.stepName(a.step_id)}
            </span>
            <span data-void-type="caption">
              {who(a.agent_id)}
              {a.on_behalf_of ? ` (on behalf of ${who(a.on_behalf_of)})` : ''}
              {a.comment ? `: ${a.comment}` : ''}
            </span>
          </void-row-text>
          <span data-void-type="caption">
            <time datetime={a.timestamp} title={a.timestamp}>{formatDateTime(a.timestamp)}</time>
          </span>
        </void-row>
      );
    }
    return null;
  }

  return (
    <void-stack gap="stack" data-activity={props.itemId}>
      {/* The full page leaves out an empty gallery: files are added in the composer. */}
      <Show when={props.compact || !attachments() || attachments()!.length > 0 || refreshError()}>
        <section data-drawer-section="attachments" aria-label="Attachments">
          <void-stack gap="tight">
            <Heading>Media &amp; files</Heading>
            <Show when={attachments.error && !attachments()}>
              <void-banner color="error">
                <void-banner-description>Could not load attachments: {errorText(attachments.error)}</void-banner-description>
              </void-banner>
            </Show>
            <Show when={refreshError()}>
              <void-banner color="warning">
                <void-banner-description>{refreshError()}</void-banner-description>
              </void-banner>
            </Show>
            <Show when={attachments()} fallback={<Show when={attachments.loading}><void-skeleton shape="text" /></Show>}>
              <MediaGallery
                itemId={props.itemId}
                attachments={attachments()!}
                controller={controller}
                onExpire={expire}
                onCapture={props.readOnly ? undefined : insertTimestamp}
                onDelete={props.readOnly || props.keepFiles ? undefined : deleteAttachment}
                disabled={sending()}
              />
            </Show>
          </void-stack>
        </section>
      </Show>

      <section data-drawer-section="comments" aria-label="Activity">
        <void-stack gap="tight">
          <Heading>Activity</Heading>
          <Show when={comments.error && !comments()}>
            <void-banner color="error">
              <void-banner-description>Could not load comments: {errorText(comments.error)}</void-banner-description>
            </void-banner>
          </Show>
          <Show
            when={timeline().length > 0}
            fallback={
              <Show when={!comments.loading} fallback={<void-skeleton shape="text" />}>
                <span data-void-type="caption">No activity yet.</span>
              </Show>
            }
          >
            <void-rows data-timeline-list="">
              <For each={timeline()} keyed={(e) => `${e.kind}:${e.id}`}>
                {(e) => {
                  // Keyed by kind and id: a row's kind never changes, its record may (an edit).
                  const first = untrack(e);
                  return first.kind === 'comment' ? (
                    <CommentEntry c={(e() as Extract<TimelineEntry, { kind: 'comment' }>).comment} />
                  ) : (
                    <SystemEntry e={first} />
                  );
                }}
              </For>
            </void-rows>
          </Show>
        </void-stack>
      </section>

      <Show when={!props.readOnly}>
        <section data-drawer-section="discussion" aria-label="Discussion">
          <void-dropzone multiple paste disabled={sending() || undefined} ref={listen('void-files', (e: Event) => addFiles((e as CustomEvent<{ files: File[] }>).detail?.files ?? []))}>
            <void-stack gap="tight">
              <void-attachment-tray
                ref={(el: HTMLElement) => {
                  el.addEventListener('void-remove', (e) => removeUpload((e as CustomEvent<{ value: string }>).detail?.value));
                  el.addEventListener('void-retry', (e) => {
                    const p = untrack(uploads).find((u) => u.key === (e as CustomEvent<{ value: string }>).detail?.value);
                    if (p) void upload(p);
                  });
                }}
              >
                <For each={uploads()} keyed={(u) => u.key}>
                  {(u) => (
                    <void-file-chip
                      value={u().key}
                      name={u().file.name}
                      bytes={u().file.size}
                      type={u().file.type || undefined}
                      thumbnail={u().thumbnail}
                      progress={u().status === 'uploading' ? '' : undefined}
                      error={u().status === 'error' ? u().error : undefined}
                      removable
                      data-upload={u().status}
                    ></void-file-chip>
                  )}
                </For>
              </void-attachment-tray>
              <void-field label={kind() === 'review' ? 'Review' : 'Comment'}>
                <void-compose-input
                  name="comment"
                  placeholder={playable() ? 'Write a comment… (@ to mention, Capture timestamp to cite a moment)' : 'Write a comment… (@ to mention)'}
                  rows={2}
                  value={draft()}
                  allow-empty={ready().length > 0 || undefined}
                  sending={sending() || undefined}
                  open={suggestions().length > 0 || undefined}
                  ref={(el: HTMLElement) => {
                    composer = el as typeof composer;
                    el.addEventListener('void-input', (e) => {
                      setDraft(eventValue(e));
                      const pos = (el as { selectionStart?: number }).selectionStart;
                      setCaret(typeof pos === 'number' ? pos : undefined);
                    });
                    el.addEventListener('void-selection-change', (e) => setCaret((e as CustomEvent<{ selectionStart: number }>).detail?.selectionStart));
                    el.addEventListener('void-select', (e) => pickMention((e as CustomEvent<{ value: string }>).detail?.value));
                    el.addEventListener('void-submit', (e) => {
                      // The server confirms the comment: keep the draft until it does.
                      e.preventDefault();
                      void send();
                    });
                  }}
                >
                  <Show when={suggestions().length > 0}>
                    <void-compose-input-suggestions>
                      <For each={suggestions()}>
                        {(p) => (
                          <void-option value={p.username} data-mention={p.username}>
                            {principalName(p)} (@{p.username})
                          </void-option>
                        )}
                      </For>
                    </void-compose-input-suggestions>
                  </Show>
                  <void-compose-input-description>Enter to send · Shift+Enter for a new line · drop or paste files</void-compose-input-description>
                  <void-compose-input-actions>
                    <void-dropzone-trigger>
                      <void-button size="sm" variant="outline" data-action="attach">
                        Attach
                      </void-button>
                    </void-dropzone-trigger>
                    <void-spacer></void-spacer>
                    <void-button size="sm" variant="filled" type="submit" data-action="post-comment" disabled={!canSend() || undefined} onClick={() => void send()}>
                      {sending() ? 'Posting…' : kind() === 'review' ? 'Post review' : 'Post'}
                    </void-button>
                  </void-compose-input-actions>
                </void-compose-input>
              </void-field>
              <void-actions data-composer-options="">
                <void-segmented-control
                  size="sm"
                  value={kind()}
                  aria-label="Post as"
                  data-action="comment-kind"
                  ref={listen('void-change', (e: Event) => setKind(eventValue(e) === 'review' ? 'review' : 'comment'))}
                >
                  <void-segmented-control-item value="comment">Comment</void-segmented-control-item>
                  <void-segmented-control-item value="review">Review</void-segmented-control-item>
                </void-segmented-control>
                <void-switch size="sm" checked={notify() || undefined} data-action="notify-sharkfin" ref={listen('void-change', (e: Event) => setNotify(eventChecked(e)))}>
                  Notify Chat
                </void-switch>
              </void-actions>
              <Show when={error()}>
                <void-banner color="error">
                  <void-banner-description>{error()}</void-banner-description>
                </void-banner>
              </Show>
              <Show when={notice()}>
                <span data-void-type="caption" role="status" data-sharkfin-notice="">
                  {notice()}
                </span>
              </Show>
            </void-stack>
          </void-dropzone>
        </section>
      </Show>
    </void-stack>
  );
}
