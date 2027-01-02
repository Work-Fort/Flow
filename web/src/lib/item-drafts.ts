// SPDX-License-Identifier: Apache-2.0
// What someone typed for a work item and has not sent yet. The quick view keeps
// it here, by item, so closing the window loses nothing while the page is open.
import { createSignal, runWithOwner, untrack, type Accessor, type Setter } from 'solid-js';
import { getAPIBase } from '../client';
import type { Attachment } from '../stores/media';

export interface PendingUpload {
  key: string;
  file: File;
  status: 'uploading' | 'done' | 'error';
  attachment?: Attachment;
  error?: string;
  thumbnail?: string;
}

/** A comment being written, with its files. */
export interface CommentDraft {
  text: Accessor<string>;
  setText: Setter<string>;
  uploads: Accessor<PendingUpload[]>;
  setUploads: Setter<PendingUpload[]>;
  kind: Accessor<'comment' | 'review'>;
  setKind: Setter<'comment' | 'review'>;
  notify: Accessor<boolean>;
  setNotify: Setter<boolean>;
}

export interface ItemDraft {
  response: Accessor<string>;
  setResponse: Setter<string>;
  reason: Accessor<string>;
  setReason: Setter<string>;
  /** The move whose reason is being written: a transition ID or `reject`; empty for none. */
  move: Accessor<string>;
  setMove: Setter<string>;
  comment: CommentDraft;
}

export function newCommentDraft(): CommentDraft {
  const [text, setText] = createSignal('');
  const [uploads, setUploads] = createSignal<PendingUpload[]>([]);
  const [kind, setKind] = createSignal<'comment' | 'review'>('comment');
  const [notify, setNotify] = createSignal(true);
  return { text, setText, uploads, setUploads, kind, setKind, notify, setNotify };
}

function newItemDraft(): ItemDraft {
  const [response, setResponse] = createSignal('');
  const [reason, setReason] = createSignal('');
  const [move, setMove] = createSignal('');
  return { response, setResponse, reason, setReason, move, setMove, comment: newCommentDraft() };
}

const unsent = (d: ItemDraft) =>
  d.response().trim() !== '' || d.reason().trim() !== '' || d.comment.text().trim() !== '' || d.comment.uploads().length > 0;

const drafts = new Map<string, ItemDraft>();
const [version, setVersion] = createSignal(0, { ownedWrite: true });

/** The draft of an item of this Fort: the same one each time the item opens. */
export function itemDraft(itemId: string): ItemDraft {
  const key = `${getAPIBase()}|${itemId}`;
  let draft = drafts.get(key);
  if (!draft) {
    // Drafts nobody wrote in are not worth keeping.
    for (const [k, d] of drafts) if (!untrack(() => unsent(d))) drafts.delete(k);
    // It outlives the window that asked for it.
    draft = runWithOwner(null, newItemDraft);
    drafts.set(key, draft);
    setVersion((v) => v + 1);
  }
  return draft;
}

/** Whether a reload of the page would lose something typed, also in a window that is closed by now. */
export function hasUnsentDrafts(): boolean {
  version();
  return [...drafts.values()].some(unsent);
}

/** Forgets every draft (tests). */
export function resetDrafts(): void {
  drafts.clear();
  setVersion((v) => v + 1);
}
