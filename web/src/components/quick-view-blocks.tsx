// SPDX-License-Identifier: Apache-2.0
// The middle of the quick view: the person it is about, if any, a strip of
// facts, then one block per kind of content. A workflow chooses them with `quick_view` in its `ui_config`;
// `StandardBlocks` is what one without blocks of its own shows.
import { createMemo, For, Show, untrack } from 'solid-js';
import type { JSX } from '@solidjs/web';
import { checklistEntries, progressOf, type ChecklistEntry, type Progress } from '../lib/checklist';
import { formatDateTime, formatShortDate, formatShortDateTime } from '../lib/datetime';
import { dueShort, dueTitle } from '../lib/due-groups';
import { eventValue, listen } from '../lib/events';
import { formatFieldValue, isEmptyValue } from '../lib/fields';
import type { GateSubjectState } from '../lib/gate-subject';
import type { ItemActivity } from '../lib/item-activity';
import { columnLabel, itemValue } from '../lib/item-columns';
import { itemLinks, type ItemLinkEntry } from '../lib/item-links';
import type { ItemDraft } from '../lib/item-drafts';
import { mediaKind } from '../lib/media';
import { mergeUIConfig, parseUIConfig, type QuickViewBlock, type QuickViewFact, type QuickViewPerson } from '../lib/ui-config';
import type { Instance } from '../stores/instances';
import type { Attachment } from '../stores/media';
import { assigneeLabel, type PrincipalDirectory } from '../stores/principals';
import { stepName, type Template } from '../stores/templates';
import type { WorkItem } from '../stores/work-items';
import { AssigneePicker } from './assignee-picker';
import { GateSubject, hasGateSubject } from './gate-subject';
import { ItemFields, WideValue } from './item-fields';
import { LinkedText, Markdown } from './markdown';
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

/** The facts of a workflow that does not choose its own. */
const STANDARD_FACTS: QuickViewFact[] = [{ key: 'assignee' }, { key: 'requester' }, { key: 'due_at' }, { key: 'link' }];
const FACT_LABELS: Record<string, string> = { requester: 'Asked by', due_at: 'Due', link: 'Link' };

/** The name of a `fields` key, with or without its prefix. */
const bareKey = (key: string) => key.replace(/^fields\./, '');
const isAssignee = (key: string) => key === 'assignee' || key === 'assigned_agent_id';

/** What a fact or a block is called: as the workflow says, as the field's hint says, or its key. */
function labelOf(ctx: BlockContext, entry: { key?: string; label?: string }): string {
  const key = entry.key ?? '';
  const bare = bareKey(key);
  return entry.label ?? uiConfigOf(ctx).field_hints?.find((h) => h.key === bare)?.label ?? FACT_LABELS[bare] ?? columnLabel(key);
}

/** The instance's settings over the template's. */
const uiConfigOf = (ctx: BlockContext) => mergeUIConfig(parseUIConfig(ctx.instance?.ui_config), parseUIConfig(ctx.template?.ui_config));

const DAY = /^\d{4}-\d{2}-\d{2}$/;
const TIME = /^\d{4}-\d{2}-\d{2}T[\d:.]+(Z|[+-]\d{2}:\d{2})$/;

/** A day, which is the same one everywhere, or a time in the viewer's zone. Other text stays as it is. */
function dateText(v: string): string {
  return DAY.test(v) ? formatShortDate(v, { timeZone: 'UTC', weekday: true }) : formatShortDateTime(v);
}
const fullDate = (v: string) => (DAY.test(v) ? dateText(v) : formatDateTime(v));

/** A value on one line: a person by name, a date as on other screens, a web address as a link. */
function FactValue(props: { ctx: BlockContext; name: string; value: unknown }) {
  const text = () => (typeof props.value === 'boolean' ? (props.value ? 'Yes' : 'No') : formatFieldValue(props.value));
  const isDate = () => DAY.test(text()) || TIME.test(text());
  const people = () => props.ctx.directory?.principals;
  const person = () => (props.name === 'requester' || people()?.some((p) => p.principal === text()) ? assigneeLabel(people(), text()) : '');
  return (
    <Show when={!isEmptyValue(props.value)} fallback="None">
      <Show
        when={person()}
        fallback={
          <span class="flow-qv-ellipsis" title={isDate() ? fullDate(text()) : text()}>
            {isDate() ? dateText(text()) : <LinkedText text={text()} />}
          </span>
        }
      >
        <PrincipalAvatar name={person()} size="1.5rem" />
        <span class="flow-qv-ellipsis" data-field={props.name}>{person()}</span>
      </Show>
    </Show>
  );
}

/** The person the item is about, when it names one. */
function PersonHeader(props: { ctx: BlockContext; person: QuickViewPerson }) {
  const said = (key: string | undefined) => {
    const v = key ? itemValue(props.ctx.item, key) : undefined;
    return isEmptyValue(v) ? '' : assigneeLabel(props.ctx.directory?.principals, formatFieldValue(v));
  };
  const name = () => said(props.person.name);
  return (
    <Show when={name()}>
      <div class="flow-qv-person" data-block="person">
        <PrincipalAvatar name={name()} size="3.5rem" />
        <div>
          <strong data-person="name">{name()}</strong>
          <Show when={said(props.person.role)}>{(role) => <span data-person="role">{role()}</span>}</Show>
        </div>
      </div>
    </Show>
  );
}

/** The strip at the top: up to four facts. */
function Facts(props: { ctx: BlockContext; facts: QuickViewFact[]; link: ItemLinkEntry | undefined }) {
  const ctx = () => props.ctx;
  const due = () => {
    const v = ctx().item.fields?.due_at;
    return typeof v === 'string' ? v : '';
  };
  /** A due day without a time, shown with its weekday. */
  const dueDay = () => (DAY.test(due()) ? dateText(due()) : undefined);
  const assignee = () => ctx().item.assigned_agent_id ?? '';
  // Without a link there is nothing to say about it.
  const shown = createMemo(() => props.facts.filter((f) => f.key !== 'link' || props.link));
  function value(key: string): JSX.Element {
    if (isAssignee(key)) {
      return (
        <dd class="flow-qv-assignee">
          <Show when={assignee()}><PrincipalAvatar name={assigneeLabel(ctx().directory?.principals, assignee())} size="1.5rem" /></Show>
          <AssigneePicker value={assignee()} directory={ctx().directory} disabled={ctx().disabled} size="sm" placeholder="Unassigned" onChange={ctx().onAssign} />
        </dd>
      );
    }
    if (key === 'link') return <dd><Show when={props.link}>{(link) => <LinkTo link={link()} />}</Show></dd>;
    if (bareKey(key) === 'due_at') {
      return <dd data-field="due_at" title={(dueDay() ?? dueTitle(due())) || undefined}>{(dueDay() ?? dueShort(due())) || 'No due date'}</dd>;
    }
    return <dd><FactValue ctx={ctx()} name={bareKey(key)} value={key === 'step' ? stepName(ctx().template, ctx().item.current_step_id) : itemValue(ctx().item, key)} /></dd>;
  }
  return (
    <Show when={shown().length > 0}>
      <dl class="flow-qv-facts" data-block="facts">
        <For each={shown()} keyed={(f) => f.key}>
          {(f) => (
            <div data-fact={f().key}>
              <dt>{labelOf(ctx(), f())}</dt>
              {value(untrack(f).key)}
            </div>
          )}
        </For>
      </dl>
    </Show>
  );
}

interface FilesProps {
  ctx: BlockContext;
  name: 'files' | 'pictures';
  title: string;
  only?: (a: Attachment) => boolean;
  /** Another block tells whether the files load. */
  quiet?: boolean;
}

function FilesBlock(props: FilesProps) {
  const act = () => props.ctx.act;
  const any = () => (act().attachments() ?? []).some((a) => !props.only || props.only(a));
  return (
    <Show when={any() || (!props.quiet && (!act().attachments() || !!act().refreshError()))}>
      <Block name={props.name} title={props.title}>
        <ItemFiles act={act()} itemId={props.ctx.item.id} readOnly={!props.ctx.canComment} keepFiles={!props.ctx.canWrite} only={props.only} quiet={props.quiet} pictures={props.name === 'pictures'} />
      </Block>
    </Show>
  );
}

function LinksBlock(props: { title: string; links: ItemLinkEntry[] }) {
  return (
    <Show when={props.links.length > 0}>
      <Block name="links" title={props.title}>
        <ul class="flow-qv-links">
          <For each={props.links}>{(l) => <li><LinkTo link={l} /></li>}</For>
        </ul>
      </Block>
    </Show>
  );
}

function ResponseBlock(props: { ctx: BlockContext; title: string }) {
  const ctx = () => props.ctx;
  const text = () => {
    const v = ctx().item.fields?.response;
    return typeof v === 'string' ? v : '';
  };
  return (
    <Show when={text() || ctx().answerable}>
      <Block name="response" title={props.title}>
        <Show when={text()}>
          <div data-field="response"><Markdown text={text()} /></div>
        </Show>
        <Show when={ctx().answerable}>
          <void-textarea
            name="response"
            aria-label={props.title}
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
  );
}

/** A checklist. Its entries are not ticked here, so their state is a mark and not a control. */
function ChecklistBlock(props: { ctx: BlockContext; title: string; entries: ChecklistEntry[] }) {
  const note = (text: string) => assigneeLabel(props.ctx.directory?.principals, text);
  return (
    <Show when={props.entries.length > 0}>
      <Block name="checklist" title={props.title}>
        <ul class="flow-qv-checklist">
          <For each={props.entries}>
            {(e) => (
              <li data-task={e.done ? 'done' : 'open'}>
                <svg role="img" aria-label={e.done ? 'Done' : 'Not done'} viewBox="0 0 24 24" width="24" height="24" fill="none" stroke-linecap="round" stroke-linejoin="round">
                  <circle cx="12" cy="12" r="11" />
                  {e.done ? <path d="M7.5 12.5l3 3 6-6.5" /> : null}
                </svg>
                <span><LinkedText text={e.text} /></span>
                {e.note ? <span class="flow-qv-checklist-note">{note(e.note)}</span> : null}
              </li>
            )}
          </For>
        </ul>
      </Block>
    </Show>
  );
}

function ProgressBlock(props: { title: string | undefined; progress: Progress | undefined }) {
  return (
    <Show when={props.progress}>
      {(p) => {
        const said = () => (p().percent ? `${Math.round(p().value)}%` : `${p().value} of ${p().max} done`);
        return (
          <Block name="progress" title={props.title ?? said()}>
            <void-progress value={p().value} max={p().max} color={p().value >= p().max ? 'success' : 'default'} aria-label={props.title ?? said()}></void-progress>
            <Show when={props.title}><span data-void-type="caption">{said()}</span></Show>
          </Block>
        );
      }}
    </Show>
  );
}

/** What an approval is for. Every workflow shows it: nobody may approve what they cannot see. */
function GateBlock(props: { ctx: BlockContext }) {
  return (
    <Show when={hasGateSubject(props.ctx.gate)}>
      <Block name="gate-subject" title="What this gate approves">
        <GateSubject state={props.ctx.gate} />
      </Block>
    </Show>
  );
}

const isPicture = (a: Attachment) => mediaKind(a.content_type) === 'image';

/** The blocks that a workflow chose, in its order. One with nothing to show is left out. */
function ChosenBlocks(props: { ctx: BlockContext; blocks: QuickViewBlock[]; links: ItemLinkEntry[] }) {
  const ctx = () => props.ctx;
  const title = (b: QuickViewBlock, standard: string) => b.label ?? standard;
  const value = (b: QuickViewBlock) => (b.key === 'description' ? ctx().item.description : ctx().item.fields?.[bareKey(b.key ?? '')]);
  const pictures = () => props.blocks.some((b) => b.type === 'pictures');
  /** The first of the two blocks with files tells whether they load. */
  const quiet = (b: QuickViewBlock) => props.blocks.find((x) => x.type === 'pictures' || x.type === 'files') !== b;
  function block(b: QuickViewBlock): JSX.Element {
    switch (b.type) {
      case 'text':
        return (
          <Show when={!isEmptyValue(value(b))}>
            <Block name="text" title={labelOf(ctx(), b)}>
              <div data-field={bareKey(b.key!)}><WideValue name={bareKey(b.key!)} value={value(b)} /></div>
            </Block>
          </Show>
        );
      case 'checklist':
        return <ChecklistBlock ctx={ctx()} title={labelOf(ctx(), b)} entries={checklistEntries(value(b))} />;
      case 'progress': {
        const progress = () => progressOf(value(b), b.max);
        // "4 of 7 done" says enough by itself, a percentage does not.
        return <ProgressBlock title={progress()?.percent ? labelOf(ctx(), b) : b.label} progress={progress()} />;
      }
      case 'pictures':
        return <FilesBlock ctx={ctx()} name="pictures" title={title(b, 'Pictures')} only={isPicture} quiet={quiet(b)} />;
      case 'files':
        return <FilesBlock ctx={ctx()} name="files" title={title(b, 'Files')} only={pictures() ? (a) => !isPicture(a) : undefined} quiet={quiet(b)} />;
      case 'links':
        return <LinksBlock title={title(b, 'Links')} links={props.links} />;
      case 'response':
        return <ResponseBlock ctx={ctx()} title={title(b, 'Response')} />;
    }
  }
  return <For each={props.blocks}>{block}</For>;
}

/** The middle of the quick view: the workflow's own facts and blocks, or the standard ones. */
export function QuickViewBlocks(props: { ctx: BlockContext }) {
  const view = createMemo(() => uiConfigOf(props.ctx).quick_view);
  const facts = () => view()?.facts ?? STANDARD_FACTS;
  const links = createMemo(() => itemLinks(props.ctx.item, props.ctx.instance));
  /** The links that the strip does not show already. */
  const more = createMemo(() => (facts().some((f) => f.key === 'link') ? links().slice(1) : links()));
  return (
    <>
      <Show when={view()?.person}>{(person) => <PersonHeader ctx={props.ctx} person={person()} />}</Show>
      <Facts ctx={props.ctx} facts={facts()} link={links()[0]} />
      <Show when={view()?.blocks} fallback={<StandardBlocks ctx={props.ctx} links={more()} />}>
        {(blocks) => (
          <>
            <GateBlock ctx={props.ctx} />
            <ChosenBlocks ctx={props.ctx} blocks={blocks()} links={more()} />
          </>
        )}
      </Show>
    </>
  );
}

function StandardBlocks(props: { ctx: BlockContext; links: ItemLinkEntry[] }) {
  const ctx = () => props.ctx;
  const instructions = () => {
    const v = ctx().item.fields?.instructions;
    return typeof v === 'string' ? v : '';
  };
  const others = createMemo(() => Object.fromEntries(Object.entries(ctx().item.fields ?? {}).filter(([k]) => !SHOWN_ELSEWHERE.has(k))));
  const hints = createMemo(() => uiConfigOf(ctx()).field_hints);
  const hasFields = () => Object.values(others()).some((v) => v !== null && v !== undefined && v !== '') || !!ctx().item.tags?.length;
  return (
    <>
      <Show when={ctx().deciding}><FilesBlock ctx={ctx()} name="files" title="Files" /></Show>
      <GateBlock ctx={ctx()} />
      <Show when={instructions()}>
        <Block name="instructions" title="Instructions">
          <div data-field="instructions"><Markdown text={instructions()} /></div>
        </Block>
      </Show>
      <Show when={ctx().item.description?.trim() || !instructions()}>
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
      <Show when={!ctx().deciding}><FilesBlock ctx={ctx()} name="files" title="Files" /></Show>
      <LinksBlock title="Links" links={props.links} />
      <ResponseBlock ctx={ctx()} title="Response" />
    </>
  );
}
