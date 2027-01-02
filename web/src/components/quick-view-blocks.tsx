// SPDX-License-Identifier: Apache-2.0
// The middle of the quick view: a strip of facts, then one block per kind of
// content. `StandardBlocks` is what a workflow without a view of its own shows.
import { createMemo, For, Show } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { formatDateTime, formatShortDateTime } from '../lib/datetime';
import { eventValue, listen } from '../lib/events';
import type { GateSubjectState } from '../lib/gate-subject';
import type { ItemActivity } from '../lib/item-activity';
import { itemLinks, type ItemLinkEntry } from '../lib/item-links';
import type { ItemDraft } from '../lib/item-drafts';
import { mergeUIConfig, parseUIConfig } from '../lib/ui-config';
import type { Instance } from '../stores/instances';
import { assigneeLabel, type PrincipalDirectory } from '../stores/principals';
import type { Template } from '../stores/templates';
import type { WorkItem } from '../stores/work-items';
import { AssigneePicker } from './assignee-picker';
import { GateSubject, hasGateSubject } from './gate-subject';
import { ItemFields } from './item-fields';
import { Markdown } from './markdown';
import { PrincipalAvatar } from './principal-avatar';
import { TagList } from './tag-list';
import { ItemFiles } from './work-item-activity';

/** Everything a block may show or change. */
export interface BlockContext {
  item: WorkItem;
  instance: Instance | undefined;
  template: Template | undefined;
  directory: PrincipalDirectory | undefined;
  act: ItemActivity;
  gate: GateSubjectState;
  draft: ItemDraft;
  /** An action runs, or the caller may not change the item. */
  disabled: boolean;
  canWrite: boolean;
  canComment: boolean;
  /** The item is at an approval step, so its files are what to decide on. */
  deciding: boolean;
  /** The item can still move, so an answer to it can be sent. */
  answerable: boolean;
  onAssign: (principal: string) => void;
}

/** Fields that the facts and the other blocks show. */
const SHOWN_ELSEWHERE = new Set(['instructions', 'action_urls', 'requester', 'due_at', 'response', 'notify_channel']);

/** One titled part of the middle. */
export function Block(props: { name: string; title: string; children: JSX.Element }) {
  return (
    <section class="flow-qv-block" data-block={props.name} aria-label={props.title}>
      <h3>{props.title}</h3>
      {props.children}
    </section>
  );
}

function LinkTo(props: { link: ItemLinkEntry }) {
  const l = () => props.link;
  return (
    <>
      {(() => {
        const link = l();
        return 'url' in link ? (
          <a href={link.url} target="_blank" rel="noopener noreferrer" data-action-url={link.kind === 'action' ? '' : undefined} data-external-link={link.kind === 'external' ? '' : undefined}>
            {link.label}
          </a>
        ) : (
          <button type="button" class="flow-qv-link" data-action={link.kind === 'chat' ? 'open-sharkfin' : 'open-combine'} data-route={link.route} title={link.title} onClick={link.open}>
            {link.label}
          </button>
        );
      })()}
    </>
  );
}

/** Up to four facts: who does it, who asked, until when, and the main link. */
function Facts(props: { ctx: BlockContext; link: ItemLinkEntry | undefined }) {
  const ctx = () => props.ctx;
  const field = (k: string) => {
    const v = ctx().item.fields?.[k];
    return typeof v === 'string' ? v : '';
  };
  const assignee = () => ctx().item.assigned_agent_id ?? '';
  const name = (id: string) => assigneeLabel(ctx().directory?.principals, id);
  return (
    <dl class="flow-qv-facts" data-block="facts">
      <div>
        <dt>Assignee</dt>
        <dd class="flow-qv-assignee">
          <Show when={assignee()}><PrincipalAvatar name={name(assignee())} size="1.5rem" /></Show>
          <AssigneePicker value={assignee()} directory={ctx().directory} disabled={ctx().disabled} size="sm" placeholder="Unassigned" onChange={ctx().onAssign} />
        </dd>
      </div>
      <div>
        <dt>Asked by</dt>
        <dd>
          <Show when={field('requester')} fallback="None">
            <PrincipalAvatar name={name(field('requester'))} size="1.5rem" />
            <span class="flow-qv-ellipsis" data-field="requester">{name(field('requester'))}</span>
          </Show>
        </dd>
      </div>
      <div>
        <dt>Due</dt>
        <dd data-field="due_at" title={formatDateTime(field('due_at')) || undefined}>{formatShortDateTime(field('due_at')) || 'No due date'}</dd>
      </div>
      <Show when={props.link}>
        {(link) => (
          <div>
            <dt>Link</dt>
            <dd><LinkTo link={link()} /></dd>
          </div>
        )}
      </Show>
    </dl>
  );
}

export function StandardBlocks(props: { ctx: BlockContext }) {
  const ctx = () => props.ctx;
  const text = (k: string) => {
    const v = ctx().item.fields?.[k];
    return typeof v === 'string' ? v : '';
  };
  const links = createMemo(() => itemLinks(ctx().item, ctx().instance));
  const others = createMemo(() => Object.fromEntries(Object.entries(ctx().item.fields ?? {}).filter(([k]) => !SHOWN_ELSEWHERE.has(k))));
  const hints = createMemo(() => mergeUIConfig(parseUIConfig(ctx().instance?.ui_config), parseUIConfig(ctx().template?.ui_config)).field_hints);
  const hasFields = () => Object.values(others()).some((v) => v !== null && v !== undefined && v !== '') || !!ctx().item.tags?.length;
  const files = () => !ctx().act.attachments() || ctx().act.attachments()!.length > 0 || !!ctx().act.refreshError();
  const Files = () => (
    <Show when={files()}>
      <Block name="files" title="Files">
        <ItemFiles act={ctx().act} itemId={ctx().item.id} readOnly={!ctx().canComment} keepFiles={!ctx().canWrite} />
      </Block>
    </Show>
  );
  return (
    <>
      <Facts ctx={ctx()} link={links()[0]} />
      <Show when={ctx().deciding}><Files /></Show>
      <Show when={hasGateSubject(ctx().gate)}>
        <Block name="gate-subject" title="What this gate approves">
          <GateSubject state={ctx().gate} />
        </Block>
      </Show>
      <Show when={text('instructions')}>
        <Block name="instructions" title="Instructions">
          <div data-field="instructions"><Markdown text={text('instructions')} /></div>
        </Block>
      </Show>
      <Show when={ctx().item.description?.trim() || !text('instructions')}>
        <Block name="description" title="Description">
          <Show when={ctx().item.description?.trim()} fallback={<span data-void-type="caption">No description.</span>}>
            <div data-field="description"><Markdown text={ctx().item.description} /></div>
          </Show>
        </Block>
      </Show>
      <Show when={hasFields()}>
        <Block name="fields" title="Fields">
          <ItemFields bare part="short" fields={others()} hints={hints()} directory={ctx().directory} />
          <ItemFields bare part="long" fields={others()} hints={hints()} directory={ctx().directory} />
          <Show when={ctx().item.tags?.length}>
            <div class="flow-qv-tags"><TagList tags={ctx().item.tags} /></div>
          </Show>
        </Block>
      </Show>
      <Show when={!ctx().deciding}><Files /></Show>
      <Show when={links().length > 1}>
        <Block name="links" title="Links">
          <ul class="flow-qv-links">
            <For each={links().slice(1)}>{(l) => <li><LinkTo link={l} /></li>}</For>
          </ul>
        </Block>
      </Show>
      <Show when={text('response') || ctx().answerable}>
        <Block name="response" title="Response">
          <Show when={text('response')}>
            <div data-field="response"><Markdown text={text('response')} /></div>
          </Show>
          <Show when={ctx().answerable}>
            <void-textarea
              name="response"
              aria-label="Response"
              placeholder="Write an answer, if this needs one"
              rows={2}
              autosize
              value={ctx().draft.response()}
              disabled={ctx().disabled}
              ref={listen('void-input', (e: Event) => ctx().draft.setResponse(eventValue(e)))}
            ></void-textarea>
          </Show>
        </Block>
      </Show>
    </>
  );
}
