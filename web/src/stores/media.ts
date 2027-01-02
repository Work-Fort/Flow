// SPDX-License-Identifier: Apache-2.0
// Work-item media attachments, comments, approvals and the linked Sharkfin
// message (Flow REST, Slice 4A). Signed `url` / `download_url` values are
// relative to Flow's base URL: resolve them with `resolveFlowUrl` before
// handing them to <video>/<img>/<a>.
import {
  CommitWorkItemAttachmentUploadRequestSchema,
  InitWorkItemAttachmentUploadRequestSchema,
  InitWorkItemAttachmentUploadResponseSchema,
  type InitWorkItemAttachmentUploadResponse,
} from '@workfort/proto';
import { FlowAPIError, flowAPI } from '../client';
import { decodeWire, encodeWire } from '../lib/wire';

export type AttachmentSource = 'upload' | 'sharkfin' | 'nexus' | string;

export interface Attachment {
  id: string;
  work_item_id: string;
  filename: string;
  content_type: string;
  size_bytes: number;
  source: AttachmentSource;
  sharkfin_attachment_id?: string;
  created_by?: string;
  created_at: string;
  /** Signed inline URL, relative to Flow's base URL. */
  url?: string;
  /** Signed download URL (Content-Disposition: attachment). */
  download_url?: string;
  url_expires_at?: string;
}

export interface SignedURL {
  url: string;
  url_expires_at: string;
}

export type CommentKind = 'comment' | 'review' | 'system';

/**
 * The Chat message that a comment's notice became. `mentions` and `error` are
 * only in the answer to creating the comment.
 */
export interface CommentNotice {
  channel?: string;
  message_id?: number;
  mentions?: string[];
  error?: string;
}

export interface Comment {
  id: string;
  work_item_id: string;
  author_principal: string;
  author_display_name?: string;
  body: string;
  attachment_ids: string[];
  attachments?: Attachment[];
  kind: CommentKind;
  created_at: string;
  edited_at?: string;
  deleted_at?: string;
  deleted: boolean;
  sharkfin_notice?: CommentNotice;
}

export interface CreateCommentBody {
  body?: string;
  attachment_ids?: string[];
  kind?: 'comment' | 'review';
  author_display_name?: string;
  notify_sharkfin?: boolean;
}

export interface UpdateCommentBody {
  body?: string;
  attachment_ids?: string[];
}

export interface Approval {
  id: string;
  work_item_id: string;
  step_id: string;
  agent_id: string;
  /** Another approver the client named; not verified. */
  on_behalf_of?: string;
  decision: string;
  comment?: string;
  timestamp: string;
}

/** `sharkfin` of GET /v1/items/{id}: the item's linked Sharkfin message. */
export interface SharkfinLink {
  channel: string;
  seq?: number;
  /** Scope route: /chat?channel=<channel>[&seq=<seq>]. */
  url: string;
  source: string;
  gate_card_id?: string;
}

/** An attachment as sent: ProtoJSON writes size_bytes as a string and leaves empty fields out. */
type WireAttachment = Omit<Attachment, 'size_bytes' | 'content_type'> & {
  size_bytes?: number | string;
  content_type?: string;
};

/**
 * Decodes GET /v1/items/{id}/attachments: a
 * workfort.flow.v1.ListWorkItemAttachmentsResponse, or the bare array earlier
 * Flow releases answer with.
 */
export function decodeAttachments(body: WireAttachment[] | { attachments?: WireAttachment[] }): Attachment[] {
  const list = Array.isArray(body) ? body : (body.attachments ?? []);
  return list.map(decodeAttachment);
}

function decodeAttachment(a: WireAttachment): Attachment {
  return { ...a, content_type: a.content_type ?? '', size_bytes: Number(a.size_bytes ?? 0) };
}

const enc = encodeURIComponent;
const item = (id: string) => `/v1/items/${enc(id)}`;

/** Starts a direct upload, or returns undefined when Flow takes the file itself. */
async function initUpload(itemId: string, file: File): Promise<InitWorkItemAttachmentUploadResponse | undefined> {
  const request = encodeWire(InitWorkItemAttachmentUploadRequestSchema, {
    filename: file.name,
    contentType: file.type,
    sizeBytes: BigInt(file.size),
  });
  try {
    return decodeWire(InitWorkItemAttachmentUploadResponseSchema, await flowAPI.post<unknown>(`${item(itemId)}/attachments/uploads`, request));
  } catch (err) {
    // 404 and 405 are from a Flow that doesn't know the route. If the item is what is
    // missing, the other upload says so.
    if (err instanceof FlowAPIError && [404, 405, 501].includes(err.status)) return undefined;
    throw err;
  }
}

async function putFile(init: InitWorkItemAttachmentUploadResponse, file: File): Promise<void> {
  const headers = new Headers();
  for (const [name, value] of Object.entries(init.headers)) {
    // The browser sets it itself, from the size of the file.
    if (name.toLowerCase() !== 'content-length') headers.set(name, value);
  }
  // The URL is the permission: the storage gets no cookies and no address of a page.
  const res = await fetch(init.uploadUrl, { method: init.method, headers, body: file, credentials: 'omit', referrerPolicy: 'no-referrer' });
  if (!res.ok) throw new FlowAPIError(res.status, res.statusText || 'Upload failed');
}

/** How long to wait before a commit whose answer was lost is sent again: it makes one attachment. */
const commitRetries = [1000, 2000, 3000];

async function commitUpload(itemId: string, uploadId: string): Promise<Attachment> {
  const path = `${item(itemId)}/attachments/uploads/${enc(uploadId)}/commit`;
  for (let attempt = 0; ; attempt++) {
    try {
      return decodeAttachment(await flowAPI.post<WireAttachment>(path, encodeWire(CommitWorkItemAttachmentUploadRequestSchema, {})));
    } catch (err) {
      const refused = err instanceof FlowAPIError && err.status < 500;
      if (refused || attempt >= commitRetries.length) throw err;
      await new Promise((resolve) => setTimeout(resolve, commitRetries[attempt]));
    }
  }
}

export const mediaAPI = {
  list: async (itemId: string) =>
    decodeAttachments(await flowAPI.get<Parameters<typeof decodeAttachments>[0]>(`${item(itemId)}/attachments`)),
  /** Sends a file straight to Flow's object storage if that takes it, else through Flow. */
  upload: async (itemId: string, file: File): Promise<Attachment> => {
    const init = await initUpload(itemId, file);
    if (init) {
      await putFile(init, file);
      return commitUpload(itemId, init.uploadId);
    }
    const form = new FormData();
    form.append('file', file, file.name);
    return flowAPI.post<Attachment>(`${item(itemId)}/attachments`, form);
  },
  attachSharkfin: (itemId: string, sharkfinAttachmentId: string) =>
    flowAPI.post<Attachment>(`${item(itemId)}/attachments`, { sharkfin_attachment_id: sharkfinAttachmentId }),
  remove: (itemId: string, attId: string) => flowAPI.delete<void>(`${item(itemId)}/attachments/${enc(attId)}`),
  url: (itemId: string, attId: string, disposition: 'inline' | 'attachment' = 'inline') =>
    flowAPI.get<SignedURL>(`${item(itemId)}/attachments/${enc(attId)}/url?disposition=${disposition}`),
  urls: (itemId: string, ids?: string[], disposition: 'inline' | 'attachment' = 'inline') =>
    flowAPI.post<{ urls: Record<string, SignedURL> }>(`${item(itemId)}/attachments/urls`, {
      ids: ids && ids.length > 0 ? ids : undefined,
      disposition,
    }),
};

export const commentsAPI = {
  list: (itemId: string) => flowAPI.get<Comment[]>(`${item(itemId)}/comments`),
  create: (itemId: string, body: CreateCommentBody) => flowAPI.post<Comment>(`${item(itemId)}/comments`, body),
  update: (itemId: string, commentId: string, body: UpdateCommentBody) =>
    flowAPI.patch<Comment>(`${item(itemId)}/comments/${enc(commentId)}`, body),
  remove: (itemId: string, commentId: string) => flowAPI.delete<Comment>(`${item(itemId)}/comments/${enc(commentId)}`),
};

export const approvalsAPI = {
  list: (itemId: string) => flowAPI.get<Approval[]>(`${item(itemId)}/approvals`),
};
