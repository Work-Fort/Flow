// SPDX-License-Identifier: Apache-2.0
// The files, comments and history of one work item, and the comment being
// written: what the full page's activity and the quick view's discussion show.
import { createEffect, createMemo, createSignal, onCleanup, untrack } from 'solid-js';
import { getAPIBase } from '../client';
import { createMediaController } from '../components/media-gallery';
import { approvalsAPI, commentsAPI, mediaAPI, type Approval, type Attachment, type Comment } from '../stores/media';
import { findPrincipal, principalName, type Principal, type PrincipalDirectory } from '../stores/principals';
import { workItemsAPI, type WorkItemHistoryEntry } from '../stores/work-items';
import { errorText } from './errors';
import { followInstance } from './instance-events';
import { newCommentDraft, type CommentDraft, type PendingUpload } from './item-drafts';
import { insertToken, isPlayable, mediaKind, mentionQuery, resolveFlowUrl, urlExpiringSoon } from './media';
import { createResource } from './resource';
import { sharkfinBase } from './sharkfin-presence';
import { createReactionReads, type ReactionReads } from './sharkfin-reactions';
import { buildTimeline } from './timeline';

export interface ItemActivityOptions {
  itemId: string;
  /** The item's instance, whose events keep the activity current; undefined while it is not known. */
  instanceId: string | undefined;
  /** Changes when the item moves or is approved: history and approvals reload. */
  version: string;
  directory: PrincipalDirectory | undefined;
  /** Where the comment being written is kept; a new one per item without it. */
  draft?: CommentDraft;
}

type Composer = HTMLElement & { value?: string; selectionStart?: number };

let uploadSeq = 0;

/** How long events are gathered before what they are about is read again. */
const GATHER_MS = 100;
/** When to read again after a reading failed; then the next event or connection has to do. */
const REREAD_MS = [1000, 4000, 10_000];

/** Keeps the entries that are shown, with links that still work: a new link would load a playing video again. */
function keepLinks(shown: readonly Attachment[] | undefined, next: Attachment[]): Attachment[] {
  const byId = new Map((shown ?? []).map((a) => [a.id, a]));
  return next.map((a) => {
    const old = byId.get(a.id);
    return old?.url && !urlExpiringSoon(old.url_expires_at) ? old : a;
  });
}

export function createItemActivity(props: ItemActivityOptions) {
  const [attachments, { mutate: setAttachments, refetch: readAttachments }] = createResource(
    () => props.itemId,
    async (id): Promise<Attachment[]> => keepLinks(untrack(attachments), await mediaAPI.list(id))
  );
  const [comments, { mutate: setComments, refetch: readComments }] = createResource(
    () => props.itemId,
    async (id): Promise<Comment[]> => {
      const next = await commentsAPI.list(id);
      const shown = new Map(untrack(comments)?.map((c) => [c.id, c.attachments]));
      return next?.map((c) => (c.attachments?.length ? { ...c, attachments: keepLinks(shown.get(c.id), c.attachments) } : c));
    }
  );
  const versioned = () => ({ id: props.itemId, v: props.version });
  // What is shown stays when it cannot be read again.
  const shownOf = <T extends { work_item_id: string }>(list: T[] | undefined, id: string) => (list ?? []).filter((e) => e.work_item_id === id);
  const [approvals, { refetch: readApprovals }] = createResource(
    versioned,
    async (s): Promise<Approval[]> => (await approvalsAPI.list(s.id).catch(() => shownOf(untrack(approvals), s.id))) ?? []
  );
  const [history, { refetch: readHistory }] = createResource(
    versioned,
    async (s): Promise<WorkItemHistoryEntry[]> => (await workItemsAPI.history(s.id).catch(() => shownOf(untrack(history), s.id))) ?? []
  );

  // --- live updates ---
  const stale = { comments: false, attachments: false, moves: false };
  let rereading = false;
  let failures = 0;
  let retrying = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let gone = false;

  function reread(what: Partial<typeof stale>, after = GATHER_MS) {
    Object.assign(stale, what);
    // What comes in during a reading may be newer than its answer: read once more after it.
    if (gone || rereading) return;
    // An event does not wait for the next try of a failed reading.
    if (retrying) clearTimeout(timer);
    if (retrying || timer === undefined) timer = setTimeout(() => void readStale(), after);
    retrying = false;
  }

  async function readStale() {
    const now = { ...stale };
    Object.assign(stale, { comments: false, attachments: false, moves: false });
    timer = undefined;
    retrying = false;
    rereading = true;
    await Promise.all([
      now.comments && readComments(),
      now.attachments && readAttachments(),
      now.moves && readApprovals(),
      now.moves && readHistory(),
    ]);
    rereading = false;
    const failed = {
      ...(now.comments && untrack(() => comments.error) ? { comments: true } : {}),
      ...(now.attachments && untrack(() => attachments.error) ? { attachments: true } : {}),
    };
    const wait = Object.keys(failed).length > 0 ? REREAD_MS[failures++] : undefined;
    const more = stale.comments || stale.attachments || stale.moves;
    if (wait === undefined) failures = 0;
    if (more) reread(wait === undefined ? {} : failed);
    else if (wait !== undefined) {
      reread(failed, wait);
      retrying = true;
    }
  }

  const all = { comments: true, attachments: true, moves: true };
  function onEvent(itemId: string, event: string) {
    if (itemId !== untrack(() => props.itemId)) return;
    if (event.startsWith('comment.')) reread({ comments: true });
    else if (event.startsWith('attachment.')) reread({ attachments: true });
    else reread(all);
  }

  const instanceId = createMemo(() => props.instanceId);
  let unfollow: (() => void) | undefined;
  createEffect(instanceId, (id) => {
    unfollow?.();
    unfollow = id ? followInstance(id, { connected: () => reread(all), event: (e) => onEvent(e.itemId, e.event) }) : undefined;
  });
  onCleanup(() => {
    gone = true;
    clearTimeout(timer);
    unfollow?.();
  });

  const order = () => (attachments() ?? []).map((a) => a.id);
  const controller = createMediaController(order);
  const playable = () => (attachments() ?? []).some(isPlayable);
  const timeline = createMemo(() => buildTimeline(comments(), approvals(), history()));

  const [error, setError] = createSignal('');
  const [notice, setNotice] = createSignal('');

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

  // --- composer ---
  const own = createMemo(() => {
    void props.itemId;
    return props.draft ?? newCommentDraft();
  });
  const draft = () => own().text();
  const uploads = () => own().uploads();
  const [caret, setCaret] = createSignal<number | undefined>(undefined);
  const [sending, setSending] = createSignal(false);
  const [me, setMe] = createSignal<string | undefined>(undefined);
  let composer: Composer | undefined;

  createEffect(
    () => props.itemId,
    () => {
      setCaret(undefined);
      setError('');
      setNotice('');
    }
  );

  async function deleteAttachment(id: string) {
    try {
      await mediaAPI.remove(props.itemId, id);
      setAttachments((list) => list?.filter((a) => a.id !== id));
      untrack(own).setUploads((u) => u.filter((p) => p.attachment?.id !== id));
    } catch (err) {
      setError(errorText(err));
    }
  }

  const ready = () => uploads().filter((u) => u.status === 'done' && u.attachment);
  const uploading = () => uploads().some((u) => u.status === 'uploading');
  const canSend = () => !sending() && !uploading() && (draft().trim() !== '' || ready().length > 0);

  function onInput(el: Composer, text: string) {
    untrack(own).setText(text);
    const pos = el.selectionStart;
    setCaret(typeof pos === 'number' ? pos : undefined);
  }

  /** Puts a token (a captured time, an emoji) where the cursor is. */
  function insert(token: string) {
    const { text, caret: at } = insertToken(untrack(draft), token, untrack(caret));
    untrack(own).setText(text);
    setCaret(at);
    if (composer?.isConnected) {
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
    const d = untrack(own);
    const itemId = untrack(() => props.itemId);
    d.setUploads((u) => u.map((p) => (p.key === entry.key ? { ...p, status: 'uploading', error: undefined } : p)));
    try {
      const att = await mediaAPI.upload(itemId, entry.file);
      d.setUploads((u) => u.map((p) => (p.key === entry.key ? { ...p, status: 'done', attachment: att } : p)));
      if (itemId === props.itemId) setAttachments((list) => [...(list ?? []).filter((a) => a.id !== att.id), att]);
    } catch (err) {
      d.setUploads((u) => u.map((p) => (p.key === entry.key ? { ...p, status: 'error', error: errorText(err) || 'Upload failed' } : p)));
    }
  }

  function addFiles(files: readonly File[]) {
    const added: PendingUpload[] = files.map((file) => ({
      key: `up_${++uploadSeq}`,
      file,
      status: 'uploading',
      thumbnail: mediaKind(file.type) === 'image' && typeof URL.createObjectURL === 'function' ? URL.createObjectURL(file) : undefined,
    }));
    untrack(own).setUploads((u) => [...u, ...added]);
    for (const e of added) void upload(e);
  }

  function removeUpload(key: string) {
    const p = untrack(uploads).find((u) => u.key === key);
    if (p?.thumbnail) URL.revokeObjectURL?.(p.thumbnail);
    untrack(own).setUploads((u) => u.filter((x) => x.key !== key));
  }

  function retryUpload(key: string) {
    const p = untrack(uploads).find((u) => u.key === key);
    if (p) void upload(p);
  }

  // The submit button fires both its click and the composer's void-submit.
  let inFlight = false;
  async function send() {
    if (inFlight || !untrack(canSend)) return;
    inFlight = true;
    const d = untrack(own);
    const sent = untrack(d.uploads);
    setSending(true);
    setError('');
    setNotice('');
    try {
      const c = await commentsAPI.create(props.itemId, {
        body: untrack(d.text).trim() || undefined,
        attachment_ids: untrack(ready).map((u) => u.attachment!.id),
        kind: untrack(d.kind),
        notify_sharkfin: untrack(d.notify),
      });
      // Its event may have brought it already.
      setComments((list) => [...(list ?? []).filter((x) => x.id !== c.id), c]);
      setMe(c.author_principal || undefined);
      if (c.sharkfin_notice?.error) setNotice(`Chat notice failed: ${c.sharkfin_notice.error}`);
      else if (c.sharkfin_notice?.channel) setNotice(`Posted to #${c.sharkfin_notice.channel.replace(/^#/, '')}`);
      for (const u of sent) if (u.thumbnail) URL.revokeObjectURL?.(u.thumbnail);
      d.setText('');
      setCaret(undefined);
      d.setUploads([]);
      d.setKind('comment');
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
    untrack(own).setText(next);
    setCaret(m.start + username.length + 2);
    if (composer) composer.value = next;
  }

  /** Ref of the `<void-compose-input>`. */
  function bindComposer(el: HTMLElement) {
    composer = el;
    el.addEventListener('void-input', (e) => onInput(el, (e as CustomEvent<{ value?: string }>).detail?.value ?? (el as Composer).value ?? ''));
    el.addEventListener('void-selection-change', (e) => setCaret((e as CustomEvent<{ selectionStart: number }>).detail?.selectionStart));
    el.addEventListener('void-select', (e) => pickMention((e as CustomEvent<{ value: string }>).detail?.value));
    el.addEventListener('void-submit', (e) => {
      // The server confirms the comment: keep the draft until it does.
      e.preventDefault();
      void send();
    });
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

  // --- reactions ---
  let reads: ReactionReads | undefined;
  /** Reads the comments' reactions from the current Fort's Chat; undefined without one. */
  function reactionReads(): ReactionReads | undefined {
    const base = sharkfinBase();
    if (!base) return undefined;
    if (reads?.base !== base) reads = createReactionReads(base);
    return reads;
  }

  const who = (principal: string) => {
    const p = findPrincipal(props.directory?.principals, principal);
    return p ? principalName(p) : principal;
  };
  const author = (c: Comment) => {
    const name = who(c.author_principal) || 'Unknown';
    // The client chose the display name, so it never hides the real author.
    const shown = c.author_display_name;
    return shown && shown !== name && shown !== c.author_principal ? `${shown} (${c.author_principal || name})` : name;
  };

  const commentAttachments = (c: Comment): Attachment[] => {
    if (c.attachments?.length) return c.attachments;
    const byId = new Map((attachments() ?? []).map((a) => [a.id, a]));
    return (c.attachment_ids ?? []).map((id) => byId.get(id)).filter((a): a is Attachment => !!a);
  };

  return {
    attachments,
    comments,
    timeline,
    controller,
    playable,
    refreshError,
    expire,
    deleteAttachment,
    error,
    notice,
    /** The comment being written. */
    draft: own,
    sending,
    ready,
    canSend,
    suggestions,
    insert,
    addFiles,
    removeUpload,
    retryUpload,
    send,
    bindComposer,
    editing,
    setEditing,
    editText,
    setEditText,
    rowBusy,
    confirmDelete,
    setConfirmDelete,
    saveEdit,
    deleteComment,
    /** The caller, once a comment told who that is. */
    me,
    who,
    author,
    commentAttachments,
    reactionReads,
    seek: (s: number) => void controller.seek(s),
    url: (u: string | undefined) => resolveFlowUrl(getAPIBase(), u),
  };
}

export type ItemActivity = ReturnType<typeof createItemActivity>;
