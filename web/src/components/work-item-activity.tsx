// SPDX-License-Identifier: Apache-2.0
// Media, discussion and history of one work item on its full page: the media
// gallery, one chronological activity timeline (comments, approvals,
// transitions) and the discussion & media composer. The parts of a comment and
// the gallery are shared with the quick view.
import { createMemo, For, Show, untrack } from 'solid-js';
import { formatDateTime } from '../lib/datetime';
import { errorText } from '../lib/errors';
import { eventChecked, eventValue, listen } from '../lib/events';
import { createItemActivity, type ItemActivity } from '../lib/item-activity';
import { initials, mediaKind, splitTimestamps } from '../lib/media';
import type { toneColor } from '../lib/step-tone';
import { openSharkfin, sharkfinLabel, type TimelineEntry } from '../lib/timeline';
import { reactionMessage } from '../lib/sharkfin-reactions';
import type { Attachment, Comment, SharkfinLink } from '../stores/media';
import { principalName, type PrincipalDirectory } from '../stores/principals';
import { CommentReactions } from './comment-reactions';
import { Markdown } from './markdown';
import { OverflowMenu } from './primitives/overflow-menu';
import { MediaGallery } from './media-gallery';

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

interface CommentProps {
  act: ItemActivity;
  c: Comment;
  /** The caller may not comment: no edit or delete. */
  readOnly?: boolean;
}

/** Edit and delete of a comment. */
export function CommentMenu(p: CommentProps) {
  const act = () => p.act;
  const c = () => p.c;
  const canEdit = () => !p.readOnly && !c().deleted && c().kind !== 'system' && (!act().me() || act().me() === c().author_principal);
  const canDelete = () => !p.readOnly && !c().deleted && c().kind !== 'system';
  return (
    <>
      <Show when={act().editing() !== c().id && act().confirmDelete() !== c().id}>
        <OverflowMenu
          size="sm"
          actions={[
            ...(canEdit()
              ? [{
                  id: 'edit-comment',
                  label: 'Edit',
                  disabled: !!act().rowBusy(),
                  onSelect: () => {
                    act().setEditText(c().body);
                    act().setEditing(c().id);
                  },
                }]
              : []),
            ...(canDelete()
              ? [{ id: 'delete-comment', label: 'Delete', destructive: true, disabled: !!act().rowBusy(), onSelect: () => act().setConfirmDelete(c().id) }]
              : []),
          ]}
        />
      </Show>
      <Show when={act().confirmDelete() === c().id}>
        <void-button size="sm" variant="filled" color="error" data-action="confirm-delete-comment" disabled={!!act().rowBusy()} onClick={() => void act().deleteComment(c().id)}>
          Confirm delete
        </void-button>
        <void-button size="sm" variant="outline" data-action="cancel-delete-comment" disabled={!!act().rowBusy()} onClick={() => act().setConfirmDelete(null)}>
          Cancel
        </void-button>
      </Show>
    </>
  );
}

/** What a comment says: its text (or the field to edit it), files and reactions. */
export function CommentContent(p: { act: ItemActivity; c: Comment; row: () => HTMLElement | undefined }) {
  const act = () => p.act;
  const c = () => p.c;
  return (
    <Show
      when={!c().deleted}
      fallback={
        <span data-void-type="caption" data-deleted-placeholder="">
          [deleted]
        </span>
      }
    >
      <Show
        when={act().editing() === c().id}
        fallback={
          <Show when={c().body}>
            <div data-comment-body="">
              <Markdown text={c().body} compact renderText={(t) => <TimestampText text={t} onSeek={act().playable() ? act().seek : undefined} />} />
            </div>
          </Show>
        }
      >
        <void-stack gap="tight">
          <void-textarea
            name="edit-comment"
            rows={2}
            autosize
            value={act().editText()}
            disabled={!!act().rowBusy()}
            ref={listen('void-input', (e: Event) => act().setEditText(eventValue(e)))}
          ></void-textarea>
          <void-actions>
            <void-button size="sm" variant="filled" data-action="save-comment" disabled={!!act().rowBusy()} onClick={() => void act().saveEdit(c().id)}>
              Save
            </void-button>
            <void-button size="sm" variant="outline" data-action="cancel-edit" disabled={!!act().rowBusy()} onClick={() => act().setEditing(null)}>
              Cancel
            </void-button>
          </void-actions>
        </void-stack>
      </Show>
      <Show when={act().commentAttachments(c()).length > 0}>
        <void-actions data-comment-attachments="">
          <For each={act().commentAttachments(c())}>
            {(a) =>
              mediaKind(a.content_type) === 'image' ? (
                <void-image
                  lightbox
                  lightbox-group={`cmt-${c().id}`}
                  expires={a.url_expires_at || undefined}
                  download-src={act().url(a.download_url) || undefined}
                  data-comment-attachment={a.id}
                  ref={listen('void-expire', () => act().expire(a.id))}
                >
                  <img src={act().url(a.url)} alt={a.filename} loading="lazy" height="96" />
                </void-image>
              ) : (
                <void-file-chip
                  value={a.id}
                  name={a.filename}
                  bytes={a.size_bytes}
                  type={a.content_type}
                  href={act().url(a.download_url || a.url) || undefined}
                  expires={a.url_expires_at || undefined}
                  data-comment-attachment={a.id}
                  ref={listen('void-expire', () => act().expire(a.id))}
                ></void-file-chip>
              )
            }
          </For>
        </void-actions>
      </Show>
      <Show when={reactionMessage(c())}>{(id) => <CommentReactions reads={act().reactionReads()} messageId={untrack(id)} row={p.row} />}</Show>
    </Show>
  );
}

interface ItemFilesProps {
  act: ItemActivity;
  itemId: string;
  readOnly?: boolean;
  keepFiles?: boolean;
  /** Shows only these of the item's files, and no gallery when there are none. */
  only?: (a: Attachment) => boolean;
  /** Another gallery of the item tells whether its files load. */
  quiet?: boolean;
  /** They are pictures to look at: only a name below each. */
  pictures?: boolean;
}

/** The item's files, as a gallery. */
export function ItemFiles(p: ItemFilesProps) {
  const act = () => p.act;
  const shown = createMemo(() => {
    const all = act().attachments();
    return p.only ? all?.filter(p.only) : all;
  });
  return (
    <>
      <Show when={!p.quiet && act().attachments.error && !act().attachments()}>
        <void-banner color="error">
          <void-banner-description>Could not load attachments: {errorText(act().attachments.error)}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={!p.quiet && act().refreshError()}>
        <void-banner color="warning">
          <void-banner-description>{act().refreshError()}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={!p.quiet && !act().attachments() && act().attachments.loading}><void-skeleton shape="text" /></Show>
      <Show when={shown() && (!p.only || shown()!.length > 0)}>
        <MediaGallery
          itemId={p.itemId}
          attachments={shown()!}
          controller={act().controller}
          onExpire={act().expire}
          onCapture={p.readOnly ? undefined : act().insert}
          onDelete={p.readOnly || p.keepFiles ? undefined : act().deleteAttachment}
          disabled={act().sending()}
          pictures={p.pictures}
        />
      </Show>
    </>
  );
}

/** The files of the comment being written. */
export function CommentUploads(p: { act: ItemActivity }) {
  return (
    <void-attachment-tray
      ref={(el: HTMLElement) => {
        el.addEventListener('void-remove', (e) => p.act.removeUpload((e as CustomEvent<{ value: string }>).detail?.value));
        el.addEventListener('void-retry', (e) => p.act.retryUpload((e as CustomEvent<{ value: string }>).detail?.value));
      }}
    >
      <For each={p.act.draft().uploads()} keyed={(u) => u.key}>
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
  );
}

/** People and agents to mention, for the `<void-compose-input>`. */
export function MentionSuggestions(p: { act: ItemActivity }) {
  return (
    <Show when={p.act.suggestions().length > 0}>
      <void-compose-input-suggestions>
        <For each={p.act.suggestions()}>
          {(who) => (
            <void-option value={who.username} data-mention={who.username}>
              {principalName(who)} (@{who.username})
            </void-option>
          )}
        </For>
      </void-compose-input-suggestions>
    </Show>
  );
}

interface Props {
  itemId: string;
  /** The item's instance, whose events keep the activity current. */
  instanceId: string | undefined;
  /** Changes when the item moves or is approved: history and approvals reload. */
  version: string;
  directory: PrincipalDirectory | undefined;
  stepName: (id: string) => string;
  /** Colour of a step's dot, as on every other screen. */
  stepColor: (id: string) => ReturnType<typeof toneColor>;
  /** The caller may not comment: no composer, edit or delete. */
  readOnly?: boolean;
  /** The caller may not change the item: no deleting its files. */
  keepFiles?: boolean;
}

export function WorkItemActivity(props: Props) {
  const act = createItemActivity(props);
  const draft = act.draft;

  function CommentEntry(p: { c: Comment }) {
    const c = () => p.c;
    let row: HTMLElement | undefined;
    return (
      <void-row data-timeline="comment" data-comment={c().id} data-comment-kind={c().kind} data-deleted={c().deleted ? '' : undefined} ref={(el: HTMLElement) => (row = el)}>
        <void-stack gap="tight" style={{ flex: '1', 'min-inline-size': '0' }}>
          <void-actions>
            <void-avatar size="sm" initials={initials(act.author(c()))} alt={act.author(c())}></void-avatar>
            <void-row-text style={{ flex: '1', 'max-inline-size': 'none' }}>
              <span>
                <strong data-author="">{act.author(c())}</strong>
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
            <CommentMenu act={act} c={c()} readOnly={props.readOnly} />
          </void-actions>
          <CommentContent act={act} c={c()} row={() => row} />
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
              {act.who(t.triggered_by)}
              {t.on_behalf_of ? ` (on behalf of ${act.who(t.on_behalf_of)})` : ''}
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
              {act.who(a.agent_id)}
              {a.on_behalf_of ? ` (on behalf of ${act.who(a.on_behalf_of)})` : ''}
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
      <Show when={!act.attachments() || act.attachments()!.length > 0 || act.refreshError()}>
        <section data-drawer-section="attachments" aria-label="Attachments">
          <void-stack gap="tight">
            <void-section-head><h2>Media &amp; files</h2></void-section-head>
            <ItemFiles act={act} itemId={props.itemId} readOnly={props.readOnly} keepFiles={props.keepFiles} />
          </void-stack>
        </section>
      </Show>

      <section data-drawer-section="comments" aria-label="Activity">
        <void-stack gap="tight">
          <void-section-head><h2>Activity</h2></void-section-head>
          <Show when={act.comments.error && !act.comments()}>
            <void-banner color="error">
              <void-banner-description>Could not load comments: {errorText(act.comments.error)}</void-banner-description>
            </void-banner>
          </Show>
          <Show
            when={act.timeline().length > 0}
            fallback={
              <Show when={act.comments() || !act.comments.loading} fallback={<void-skeleton shape="text" />}>
                <span data-void-type="caption">No activity yet.</span>
              </Show>
            }
          >
            <void-rows data-timeline-list="">
              <For each={act.timeline()} keyed={(e) => `${e.kind}:${e.id}`}>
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
          <void-dropzone multiple paste disabled={act.sending() || undefined} ref={listen('void-files', (e: Event) => act.addFiles((e as CustomEvent<{ files: File[] }>).detail?.files ?? []))}>
            <void-stack gap="tight">
              <CommentUploads act={act} />
              <void-field label={draft().kind() === 'review' ? 'Review' : 'Comment'}>
                <void-compose-input
                  name="comment"
                  placeholder={act.playable() ? 'Write a comment… (@ to mention, Capture timestamp to cite a moment)' : 'Write a comment… (@ to mention)'}
                  rows={2}
                  value={draft().text()}
                  allow-empty={act.ready().length > 0 || undefined}
                  sending={act.sending() || undefined}
                  open={act.suggestions().length > 0 || undefined}
                  ref={act.bindComposer}
                >
                  <MentionSuggestions act={act} />
                  <void-compose-input-description>Enter to send · Shift+Enter for a new line · drop or paste files</void-compose-input-description>
                  <void-compose-input-actions>
                    <void-dropzone-trigger>
                      <void-button size="sm" variant="outline" data-action="attach">
                        Attach
                      </void-button>
                    </void-dropzone-trigger>
                    <void-spacer></void-spacer>
                    <void-button size="sm" variant="filled" type="submit" data-action="post-comment" disabled={!act.canSend() || undefined} onClick={() => void act.send()}>
                      {act.sending() ? 'Posting…' : draft().kind() === 'review' ? 'Post review' : 'Post'}
                    </void-button>
                  </void-compose-input-actions>
                </void-compose-input>
              </void-field>
              <void-actions data-composer-options="">
                <void-segmented-control
                  size="sm"
                  value={draft().kind()}
                  aria-label="Post as"
                  data-action="comment-kind"
                  ref={listen('void-change', (e: Event) => draft().setKind(eventValue(e) === 'review' ? 'review' : 'comment'))}
                >
                  <void-segmented-control-item value="comment">Comment</void-segmented-control-item>
                  <void-segmented-control-item value="review">Review</void-segmented-control-item>
                </void-segmented-control>
                <void-switch size="sm" checked={draft().notify() || undefined} data-action="notify-sharkfin" ref={listen('void-change', (e: Event) => draft().setNotify(eventChecked(e)))}>
                  Notify Chat
                </void-switch>
              </void-actions>
              <Show when={act.error()}>
                <void-banner color="error">
                  <void-banner-description>{act.error()}</void-banner-description>
                </void-banner>
              </Show>
              <Show when={act.notice()}>
                <span data-void-type="caption" role="status" data-sharkfin-notice="">
                  {act.notice()}
                </span>
              </Show>
            </void-stack>
          </void-dropzone>
        </section>
      </Show>
    </void-stack>
  );
}
