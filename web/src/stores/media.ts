// SPDX-License-Identifier: Apache-2.0
// Work-item media attachments, comments, approvals and the linked Sharkfin
// message (Flow REST, Slice 4A). Signed `url` / `download_url` values are
// relative to Flow's base URL: resolve them with `resolveFlowUrl` before
// handing them to <video>/<img>/<a>.
import { flowAPI } from '../client';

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
  return list.map((a) => ({ ...a, content_type: a.content_type ?? '', size_bytes: Number(a.size_bytes ?? 0) }));
}

const enc = encodeURIComponent;
const item = (id: string) => `/v1/items/${enc(id)}`;

export const mediaAPI = {
  list: async (itemId: string) =>
    decodeAttachments(await flowAPI.get<Parameters<typeof decodeAttachments>[0]>(`${item(itemId)}/attachments`)),
  upload: (itemId: string, file: File) => {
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
