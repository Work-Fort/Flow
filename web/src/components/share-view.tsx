// SPDX-License-Identifier: Apache-2.0
// `/flow/templates/<id>/share`: shares a workflow to the store. The person
// says what people see there, looks at everything that goes along and chooses
// what replaces the names in the texts. What they enter is kept in Flow, so it
// is still there when they come back from the store.
import { createEffect, createMemo, createSignal, flush, For, onCleanup, Show, untrack } from 'solid-js';
import type { JSX } from '@solidjs/web';
import type { ExportTemplateResponse } from '@workfort/proto';
import { adoptStyles } from '../lib/adopt-styles';
import { useBusy } from '../lib/busy';
import type { SharePage } from '../lib/deeplink';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { createResource } from '../lib/resource';
import {
  choicesFor,
  count,
  editsFrom,
  exampleGroups,
  excerptParts,
  leftOut,
  namesIn,
  replaceNames,
  replacementsFor,
  sentenceWith,
  slotKind,
  suggestionFor,
  textGroups,
  textsOf,
  withNames,
  type FoundName,
  type SharedText,
  type TextField,
  type TextGroup,
} from '../lib/share';
import { abilitiesOf, abilitySummary, instructionsOf, isCareful, readable, rulesOf, sentenceOf, stepsOf } from '../lib/workflow-facts';
import { fetchInstances } from '../stores/instances';
import { digestOf, exportTemplate, fetchStore, handOver, loadDraft, saveListing, saveReplacements, type Listing } from '../stores/share';
import { fetchTemplate } from '../stores/templates';
import { isPlainClick } from './primitives/item-link';
import { WorkflowPreview } from './workflow-preview';

const CSS = `
.flow-share { inline-size: 100%; max-inline-size: 61.5rem; margin-inline: auto; display: flex; flex-direction: column; gap: var(--void-space-6); }
.flow-share-back { display: inline-flex; align-self: flex-start; align-items: center; gap: var(--void-space-2); min-block-size: 2.75rem; margin-block: calc(-1 * var(--void-space-3)); color: var(--void-color-text-muted); text-decoration: none; }
.flow-share-back:hover { color: var(--void-color-text); }
.flow-share void-rows { border: 1px solid var(--void-color-border); border-radius: var(--void-radius-lg); --void-rows-rule-edge: 0; max-inline-size: none; overflow: hidden; }
.flow-share void-row { padding-inline: var(--void-space-5); justify-content: flex-start; column-gap: var(--void-space-4); }
.flow-share void-row > void-row-text { flex: 1 1 0; min-inline-size: 0; max-inline-size: none; overflow-wrap: anywhere; }
.flow-share void-row-text > :first-child { font-weight: var(--void-weight-medium); }
.flow-share void-row-text a { color: inherit; text-decoration: none; }
.flow-share-control { flex: 0 1 22.5rem; min-inline-size: 0; }
.flow-share-control > * { inline-size: 100%; }
.flow-share-more { flex-wrap: nowrap; }
.flow-share-more[data-more^="example-"] [data-void-type="caption"] { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.flow-share-sign { flex: none; color: var(--void-color-text-muted); }
.flow-share-effect { display: inline-flex; flex: none; }
.flow-share-effect[data-careful] > svg { color: var(--void-color-caution); }
.flow-share-control > * + * { margin-block-start: var(--void-space-2); }
.flow-share-number { align-self: flex-start; min-inline-size: 1.5rem; color: var(--void-color-text-muted); font-variant-numeric: tabular-nums; }
.flow-share-muted { color: var(--void-color-text-muted); }
.flow-share-quote { padding-inline-start: var(--void-space-3); border-inline-start: 2px solid var(--void-color-border); white-space: pre-wrap; }
.flow-share-name { background: color-mix(in oklab, var(--void-color-warning) 30%, transparent); color: var(--void-color-text); border-radius: var(--void-radius-sm); padding-inline: 0.25em; }
.flow-share-text { flex-flow: column nowrap; align-items: stretch; }
.flow-share-text > * { flex: none; max-inline-size: none; }
.flow-share-end { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: var(--void-space-3); color: var(--void-color-text-muted); }
.flow-share-end > void-actions { margin-inline-start: auto; }
.flow-share-box { display: flex; flex-wrap: wrap; align-items: center; gap: var(--void-space-3) var(--void-space-4); padding: var(--void-space-4) var(--void-space-5); border: 1px solid var(--flow-share-tone); border-radius: var(--void-radius-lg); background: color-mix(in oklab, var(--flow-share-tone) 10%, transparent); }
.flow-share-box > svg { flex: none; color: var(--flow-share-tone); }
.flow-share-box > span { flex: 1 1 12rem; }
.flow-share-box[data-box="progress"] { --flow-share-tone: var(--void-color-info); }
.flow-share-box[data-box="failed"] { --flow-share-tone: var(--void-color-error); }
@media (max-width: 47.99rem) {
  .flow-share void-row { padding-inline: var(--void-space-4); }
  .flow-share-more:has(> void-badge) { display: grid; grid-template-columns: auto 1fr auto; row-gap: var(--void-space-3); }
  .flow-share-more > void-badge { grid-area: 2 / 2; justify-self: start; }
  .flow-share-more:has(> void-badge) > svg:last-child { grid-area: 1 / 3 / span 2; align-self: center; }
  .flow-share void-row:has(> .flow-share-control) { flex-flow: column nowrap; align-items: stretch; }
  .flow-share void-row:has(> .flow-share-control) > * { flex: none; }
  .flow-share-end > void-actions, .flow-share-box > void-actions { flex: 1 1 100%; }
  .flow-share-end void-button, .flow-share-box void-button { flex: 1 1 0; }
}
`;

const ICONS = {
  back: 'm15 18-6-6 6-6',
  next: 'm9 6 6 6-6 6',
  screens: 'M4 5h16v11H4zM9 20h6',
  steps: 'M9 6h11M9 12h11M9 18h11M4.5 6h.01M4.5 12h.01M4.5 18h.01',
  effects: 'M12 3 5 5.5V11c0 4.5 2.9 8 7 10 4.1-2 7-5.5 7-10V5.5L12 3Zm-3 9 2.2 2.2L15.3 10',
  agent: 'M12 4v4M7 8h10a2 2 0 0 1 2 2v7a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2v-7a2 2 0 0 1 2-2M2 13v2M22 13v2M9 13v1M15 13v1',
  people: 'M9 4a3.5 3.5 0 1 0 0 7a3.5 3.5 0 0 0 0-7M2.5 20a6.5 6.5 0 0 1 13 0M15.5 4.3a3.5 3.5 0 0 1 0 6.4M18 14.2a6.5 6.5 0 0 1 3.5 5.8',
  text: 'M6 3h8l5 5v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1M14 3v5h5M9 13h6M9 17h6',
  upload: 'M12 16V4M7 9l5-5l5 5M4 20h16',
  chat: 'M12 4a8 8 0 0 1 0 16 8.5 8.5 0 0 1-3.5-.7L4 20.5l1.3-4A8 8 0 0 1 12 4Z',
  code: 'm8 7-5 5 5 5M16 7l5 5-5 5',
  warning: 'M12 4 2.8 20h18.4L12 4Zm0 6v4.5M12 17.3h.01',
} as const;

function Icon(props: { name: keyof typeof ICONS; size?: string }) {
  return (
    <svg class="flow-share-sign" viewBox="0 0 24 24" width={props.size ?? '1.5rem'} height={props.size ?? '1.5rem'} fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <path d={ICONS[props.name]} />
    </svg>
  );
}

const signOf = (action: string): keyof typeof ICONS => {
  if (isCareful(action)) return 'warning';
  if (['wake', 'timed_wake', 'restart_worker', 'memory_review'].includes(action)) return 'agent';
  if (['post_message', 'gate_card'].includes(action)) return 'chat';
  return ['create_item', 'transition', 'update_fields', 'link'].includes(action) ? 'text' : 'code';
};

/** The page with the texts that are only names. */
const OTHER = 'other';
/** What the other texts are, by the start of their place. */
const OTHER_PARTS: [string, string][] = [
  ['steps', 'Steps'],
  ['transitions', 'Buttons'],
  ['ui_config', 'Fields'],
  ['slots', 'People, agents and connections'],
  ['', 'Other texts'],
];
/** Value of the choice that opens a field. No name has a line feed. */
const ELSE = '\n';

const LICENSES = ['Apache-2.0', 'MIT', 'BSD-3-Clause', 'CC0-1.0'];
/** The store has the same list (#workfort-design#1267). */
const CATEGORIES = ['approvals', 'development', 'operations', 'planning', 'support', 'other'];
const capital = (slug: string) => slug.replace(/-/g, ' ').replace(/^./, (c) => c.toUpperCase());

const TITLES: Record<Exclude<SharePage, 'names'>, string> = {
  screens: 'Screens',
  steps: 'Steps',
  effects: 'What it may do',
  connections: 'People, agents and connections',
};

const SAVE_AFTER_MS = 400;

interface Props {
  /** ID or key. */
  templateId: string;
  /** The board whose rules go along. Without one, the first that uses the workflow. */
  instanceId?: string;
  page?: SharePage;
  /** Names and screens: the group of texts or the example that is open. */
  text?: string;
  backHref: string;
  onBack: () => void;
  pageHref: (page?: SharePage, text?: string) => string;
  onPage: (page?: SharePage, text?: string) => void;
}

/** Everything about one workflow that doesn't change while it is being shared. */
interface Loaded {
  id: string;
  instanceId?: string;
  originals: SharedText[];
}

type Part = 'listing' | 'texts' | 'names';

export function ShareView(props: Props) {
  adoptStyles(CSS);
  const aborter = new AbortController();

  const [listing, setListing] = createSignal<Listing>({ name: '', sentence: '', category: CATEGORIES[0]!, license: LICENSES[0]!, shared: '' }, { ownedWrite: true });
  const [edits, setEdits] = createSignal<ReadonlyMap<string, string>>(new Map(), { ownedWrite: true });
  const [names, setNames] = createSignal<ReadonlyMap<string, string>>(new Map(), { ownedWrite: true });
  /** The workflow with the person's texts, and the names still in it. */
  const [shown, setShown] = createSignal<ExportTemplateResponse | null>(null, { ownedWrite: true });
  const [failure, setFailure] = createSignal('');
  /** The store couldn't be reached: what would have been handed over. */
  const [unsent, setUnsent] = createSignal<ExportTemplateResponse | null>(null);
  const [working, setWorking] = createSignal(false);

  const [loaded, { refetch }] = createResource<Loaded>(async () => {
    const [template, draft, instances] = await Promise.all([
      fetchTemplate(props.templateId),
      loadDraft(props.templateId),
      props.instanceId ? [] : fetchInstances().catch(() => []),
    ]);
    const instanceId = props.instanceId ?? instances.find((i) => i.template_id === template.id && i.status === 'active')?.id;
    const plain = await exportTemplate(template.id, instanceId, []);
    const originals = textsOf(plain.canonicalBundle);
    const kept = editsFrom(draft.texts, originals);
    const first: Listing = { name: template.name, sentence: template.description.split('\n')[0]!.trim(), category: CATEGORIES[0]!, license: LICENSES[0]!, shared: '' };
    setListing(draft.listing ?? first);
    setEdits(kept);
    setNames(new Map(draft.names.map((n) => [n.matchedText, n.replacement])));
    const changes = replacementsFor(originals, withName(kept, (draft.listing ?? first).name), new Map());
    setShown(changes.length ? await exportTemplate(template.id, instanceId, changes) : plain);
    lookedAt = JSON.stringify(changes);
    return { id: template.id, instanceId, originals };
  });

  /** The name on the page is a text of the workflow as well. */
  function withName(texts: ReadonlyMap<string, string>, name: string): ReadonlyMap<string, string> {
    return name.trim() ? new Map(texts).set('name', name.trim()) : texts;
  }

  // --- The draft: saved shortly after each change, one request at a time. ---
  const [unsaved, setUnsaved] = createSignal(false, { ownedWrite: true });
  useBusy(unsaved);
  const dirty = new Set<Part>();
  let timer: ReturnType<typeof setTimeout> | undefined;
  let saving: Promise<void> = Promise.resolve();

  async function write(part: Part): Promise<void> {
    const { id, originals } = untrack(loaded)!;
    if (part === 'listing') return void (await saveListing(id, untrack(listing)));
    if (part === 'texts') {
      const now = untrack(edits);
      return void (await saveReplacements(id, 'texts', originals.flatMap((o) => (now.has(o.location) ? [{ location: o.location, matchedText: o.text, replacement: now.get(o.location)! }] : []))));
    }
    // A name is found again by its text; the place only says where it was first.
    const at = new Map(untrack(found).map((f) => [f.name, f.locations[0]!]));
    await saveReplacements(id, 'names', [...untrack(names)].map(([name, replacement]) => ({ location: at.get(name) ?? 'description', matchedText: name, replacement })));
  }

  /** Writes what isn't saved yet. Throws if that failed: it stays unsaved then. */
  function save(): Promise<void> {
    clearTimeout(timer);
    const run = saving.catch(() => {}).then(async () => {
      for (const part of [...dirty]) {
        dirty.delete(part);
        try {
          await write(part);
        } catch (e) {
          dirty.add(part);
          throw e;
        }
      }
      if (dirty.size === 0) setUnsaved(false);
    });
    saving = run;
    return run;
  }
  const saveOrSay = () => save().then(() => true, (e) => { setFailure(errorText(e)); return false; });

  function changed(part: Part) {
    dirty.add(part);
    setUnsaved(true);
    setFailure('');
    setUnsent(null);
    clearTimeout(timer);
    timer = setTimeout(() => void saveOrSay(), SAVE_AFTER_MS);
  }
  onCleanup(() => {
    if (dirty.size) void save().catch(() => {});
    aborter.abort();
  });

  function change(next: Partial<Listing>) {
    setListing((l) => ({ ...l, ...next }));
    changed('listing');
    flush();
  }
  function editText(field: TextField, value: string) {
    const original = loaded()!.originals.find((o) => o.location === field.location)?.text ?? '';
    const same = value === original || value === replaceNames(original, chosen());
    setEdits((m) => {
      const next = new Map(m);
      for (const at of [field.location, ...(field.also ?? [])]) {
        if (same) next.delete(at);
        else next.set(at, value);
      }
      return next;
    });
    changed('texts');
    flush();
  }
  function chooseName(name: string, replacement: string) {
    setNames((m) => new Map(m).set(name, replacement));
    changed('names');
    flush();
  }

  /** The changes that `shown` was made with. */
  let lookedAt = '';
  const textChanges = () => replacementsFor(untrack(loaded)!.originals, withName(untrack(edits), untrack(listing).name), new Map());

  /** Looks for names again, in the texts as they are now. */
  async function look(): Promise<ExportTemplateResponse | null> {
    const { id, instanceId } = untrack(loaded)!;
    const request = textChanges();
    try {
      const next = await exportTemplate(id, instanceId, request);
      lookedAt = JSON.stringify(request);
      setShown(next);
      flush();
      return next;
    } catch (e) {
      setFailure(errorText(e));
      return null;
    }
  }

  const bundle = () => shown()?.bundle;
  const found = createMemo<FoundName[]>(() => namesIn(shown()?.findings ?? []));
  const undecided = createMemo(() => found().filter((f) => !names().has(f.name)));
  const chosenFor = (f: FoundName) => names().get(f.name) ?? suggestionFor(f, bundle()!);
  /** What replaces each name, also where the person hasn't decided yet. */
  const chosen = createMemo<ReadonlyMap<string, string>>(() => new Map([...names(), ...undecided().map((f) => [f.name, chosenFor(f)] as const)]));
  /** The workflow as it will be sent. */
  const sent = createMemo(() => {
    const now = shown();
    return now ? withNames(now.canonicalBundle, chosen()) : undefined;
  });
  // Made again only after a look, so nothing moves while somebody types. An emptied text stays in the list.
  const texts = createMemo<SharedText[]>(() => {
    if (!shown()) return [];
    const now = untrack(edits);
    return (loaded()?.originals ?? []).map((o) => ({ ...o, text: now.get(o.location) ?? o.text }));
  });
  const groups = createMemo<TextGroup[]>(() => (bundle() ? textGroups(texts(), bundle()!).sort((a, b) => rankOf(b) - rankOf(a)) : []));
  /** What agents are told comes first, then the other texts with names. */
  const rankOf = (g: TextGroup) => (g.agent ? 2 : namesOf(g) ? 1 : 0);
  const mainGroups = createMemo(() => groups().filter((g) => g.prose || namesOf(g) > 0));
  const otherGroups = createMemo(() => groups().filter((g) => !g.prose && namesOf(g) === 0));
  const otherParts = createMemo(() => OTHER_PARTS.map(([part, title], i) => ({
    title,
    groups: otherGroups().filter((g) => OTHER_PARTS.findIndex(([p]) => g.id.startsWith(p)) === i),
  })).filter((p) => p.groups.length > 0));
  /** Names with the field for something else open. */
  const [writing, setWriting] = createSignal<ReadonlySet<string>>(new Set(), { ownedWrite: true });
  const writes = (f: FoundName) => writing().has(f.name) || !choicesFor(f, bundle()!).some((c) => c.value === chosenFor(f));
  function choose(f: FoundName, value: string) {
    setWriting((s) => {
      const next = new Set(s);
      if (value === ELSE) next.add(f.name);
      else next.delete(f.name);
      return next;
    });
    chooseName(f.name, value === ELSE ? '' : value);
  }
  const sentenceOfName = (f: FoundName) => {
    const text = untrack(edits).get(f.first.location) ?? loaded()!.originals.find((o) => o.location === f.first.location)?.text ?? '';
    return sentenceWith(text, f.name) ?? f.first.excerpt;
  };
  const examples = createMemo<TextGroup[]>(() => (bundle() ? exampleGroups(texts(), loaded()?.originals ?? [], bundle()!) : []));
  const openExample = createMemo(() => (props.page === 'screens' && props.text ? examples().find((g) => g.id === props.text) : undefined));
  const openGroup = createMemo(() => (props.page === 'names' && props.text ? groups().find((g) => g.id === props.text) : undefined));
  const namesOf = (g: TextGroup) => found().filter((f) => f.locations.some((at) => g.fields.some((t) => t.location === at))).length;

  // Cancel puts back what a page had when it was opened.
  let before: { edits: ReadonlyMap<string, string>; names: ReadonlyMap<string, string> } = { edits: new Map(), names: new Map() };
  createEffect(
    () => (loaded() ? `${props.page ?? ''} ${props.text ?? ''}` : undefined),
    (page) => {
      if (page === undefined) return;
      before = untrack(() => ({ edits: edits(), names: names() }));
      // Also after the browser's own Back.
      if (JSON.stringify(textChanges()) !== lookedAt) void look();
    }
  );

  function leaveTo(page?: SharePage, text?: string) {
    setFailure('');
    props.onPage(page, text);
  }
  async function done(page?: SharePage) {
    if (working()) return;
    setWorking(true);
    try {
      if (props.page === 'names' && !props.text) {
        // What the page showed as chosen is what the person agreed to.
        const now = new Map(names());
        for (const f of undecided()) now.set(f.name, chosenFor(f));
        setNames(now);
        changed('names');
        flush();
      }
      const ok = await look();
      if (ok && (await saveOrSay())) leaveTo(page);
    } finally {
      setWorking(false);
    }
  }
  function cancel(page?: SharePage) {
    if (edits() !== before.edits) {
      setEdits(before.edits);
      changed('texts');
    }
    if (names() !== before.names) {
      setNames(before.names);
      changed('names');
    }
    flush();
    leaveTo(page);
  }

  async function goOn() {
    if (working() || !listing().name.trim()) return;
    setWorking(true);
    setFailure('');
    setUnsent(null);
    try {
      const now = await look();
      if (!now || !(await saveOrSay())) return;
      if (undecided().length > 0) return leaveTo('names');
      const { id, instanceId, originals } = loaded()!;
      const l = listing();
      const ready = await exportTemplate(id, instanceId, replacementsFor(originals, withName(edits(), l.name), names())).catch((e) => {
        setFailure(errorText(e));
        return null;
      });
      if (!ready) return;
      let url: string;
      try {
        const store = await fetchStore();
        if (!store) throw new Error('no store');
        url = await handOver(store, ready, l, replaceNames(l.sentence.trim(), names()), aborter.signal);
      } catch {
        if (!aborter.signal.aborted) setUnsent(ready);
        return;
      }
      window.open(url, '_blank', 'noopener,noreferrer');
      change({ shared: await digestOf(ready.canonicalBundle) });
      await saveOrSay();
    } finally {
      setWorking(false);
    }
  }

  /** For a person who can't reach the store from here. */
  function download() {
    const ready = unsent();
    if (!ready) return;
    const url = URL.createObjectURL(new Blob([ready.canonicalBundle], { type: 'application/json' }));
    const a = document.createElement('a');
    a.href = url;
    a.download = `${ready.bundle?.key || 'workflow'}.json`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 10_000);
  }

  async function seeProgress() {
    try {
      const store = await fetchStore();
      if (!store) throw new Error('No store');
      window.open(`${store}/my-submissions`, '_blank', 'noopener,noreferrer');
    } catch (e) {
      setFailure(errorText(e));
    }
  }

  const go = (run: () => void) => (e: MouseEvent) => {
    if (!isPlainClick(e)) return;
    e.preventDefault();
    run();
  };

  // --- Pieces ---
  const Back = (p: { href: string; onBack: () => void; children: JSX.Element }) => (
    <a class="flow-share-back" href={p.href} data-action="back" onClick={go(() => p.onBack())}>
      <Icon name="back" size="1.25rem" />
      {p.children}
    </a>
  );
  const Head = (p: { title: string; text?: string }) => (
    <void-page-head flush>
      <h1>{p.title}</h1>
      <Show when={p.text}><p>{p.text}</p></Show>
    </void-page-head>
  );
  const Line = (p: { name: string; label: string; caption: string; children: JSX.Element }) => (
    <void-row data-line={p.name}>
      <void-row-text>
        <span>{p.label}</span>
        <span data-void-type="caption">{p.caption}</span>
      </void-row-text>
      <div class="flow-share-control">{p.children}</div>
    </void-row>
  );
  const Choice = (p: { name: string; label: string; value: string; options: { value: string; label: string }[]; onChoose: (v: string) => void }) => (
    <void-select aria-label={p.label} ref={listen('void-change', (e: Event) => p.onChoose(eventValue(e)))}>
      <select name={p.name}>
        <For each={p.options}>{(o) => <option value={o.value} selected={o.value === p.value}>{o.label}</option>}</For>
      </select>
    </void-select>
  );
  const More = (p: { icon?: keyof typeof ICONS; title: string; caption: string; badge?: string; page?: SharePage; text?: string }) => (
    <void-row class="flow-share-more" data-more={p.text ?? p.page ?? ''}>
      <Show when={p.icon}>{(icon) => <Icon name={icon()} />}</Show>
      <void-row-text>
        <Show when={p.page} fallback={<span>{p.title}</span>}>
          <a href={props.pageHref(p.page, p.text)} onClick={go(() => leaveTo(p.page, p.text))}>{p.title}</a>
        </Show>
        <span data-void-type="caption">{p.caption}</span>
      </void-row-text>
      <Show when={p.badge}><void-badge color="warning" variant="outline">{p.badge}</void-badge></Show>
      <Show when={p.page}><Icon name="next" size="1.25rem" /></Show>
    </void-row>
  );
  const Problem = () => (
    <Show when={failure()}>
      <void-alert color="error" data-error=""><void-alert-description>{failure()}</void-alert-description></void-alert>
    </Show>
  );
  const Editor = (p: { field: TextField }) => {
    // Not followed while it is typed in: the caret would jump.
    // It has the text as it will be sent.
    const start = untrack(() => replaceNames(edits().get(p.field.location) ?? p.field.text, chosen()));
    const long = start.length > 60 || start.includes('\n');
    const write = listen('void-input', (e: Event) => editText(p.field, eventValue(e)));
    return (
      <void-row class={long ? 'flow-share-text' : undefined} data-text={p.field.location}>
        <void-row-text><span>{p.field.label}</span></void-row-text>
        <div class={long ? undefined : 'flow-share-control'}>
          <Show when={p.field.options}>
            {(options) => <Choice name="example" label={p.field.label} value={start} options={[...new Set([...options(), start])].map((o) => ({ value: o, label: o }))} onChoose={(v) => editText(p.field, v)} />}
          </Show>
          <Show when={!p.field.options && long}>
            <void-textarea aria-label={p.field.label} rows={3} autosize value={start} ref={write}></void-textarea>
          </Show>
          <Show when={!p.field.options && !long}>
            <void-input aria-label={p.field.label} value={start} ref={write}></void-input>
          </Show>
        </div>
      </void-row>
    );
  };
  const End = (p: { page?: SharePage }) => (
    <div class="flow-share-end">
      <void-actions>
        <void-button variant="outline" data-action="cancel" disabled={working()} onClick={() => cancel(p.page)}>Cancel</void-button>
        <void-button variant="filled" data-action="done" disabled={working()} onClick={() => void done(p.page)}>Done</void-button>
      </void-actions>
    </div>
  );
  const withWho = (sentence: string, who?: string) => (who ? `${sentence}: ${who}` : sentence);
  const shareTitle = () => `Share ${listing().name.trim()}`;
  const BackToShare = () => <Back href={props.pageHref()} onBack={() => leaveTo()}>{shareTitle()}</Back>;

  const Start = () => (
    <>
      {/* "Share a workflow" once the App Store has that list. */}
      <Back href={props.backHref} onBack={() => props.onBack()}>Boards</Back>
      <Head title={shareTitle()} text="Anyone can find it in the store and add it." />
      <Show when={listing().shared}>
        <div class="flow-share-box" data-box="progress" role="status">
          <Icon name="upload" />
          <span>Follow the progress on the WorkFort Apps website.</span>
          <void-actions>
            <void-button variant="outline" data-action="progress" onClick={() => void seeProgress()}>See progress</void-button>
          </void-actions>
        </div>
      </Show>
      <void-rows>
        <Line name="name" label="Name" caption="What people see in the store">
          <void-input name="name" aria-label="Name" maxlength={120} value={listing().name} ref={listen('void-input', (e: Event) => change({ name: eventValue(e) }))}></void-input>
        </Line>
        <Line name="sentence" label="In one sentence" caption="What it is good for">
          <void-input name="sentence" aria-label="In one sentence" maxlength={240} value={listing().sentence} ref={listen('void-input', (e: Event) => change({ sentence: eventValue(e) }))}></void-input>
        </Line>
        <Line name="category" label="Category" caption="Where people find it">
          <Choice name="category" label="Category" value={listing().category} options={[...new Set([...CATEGORIES, listing().category])].filter(Boolean).map((c) => ({ value: c, label: capital(c) }))} onChoose={(category) => change({ category })} />
        </Line>
        <Line name="license" label="License" caption="What others may do with it">
          <Choice name="license" label="License" value={listing().license} options={[...new Set([...LICENSES, listing().license])].filter(Boolean).map((c) => ({ value: c, label: c }))} onChoose={(license) => change({ license })} />
        </Line>
      </void-rows>
      <Show when={sent()}>
        {(b) => (
          <>
            <void-section>
              <void-section-head><h2>Shared</h2></void-section-head>
              <void-rows>
                <More icon="screens" title="Screens" caption={`${count(b().previewScreens.length, 'screen')} with example data`} page="screens" />
                <More icon="steps" title="Steps" caption={b().steps.map((s) => s.name).join(', ')} page="steps" />
                <More icon="effects" title="What it may do" caption={abilitySummary(abilitiesOf(b()))} page="effects" />
                <More icon="agent" title="What agents are told" caption={count(instructionsOf(b()).length, 'instruction')} badge={undecided().length ? `${count(undecided().length, 'name')} found` : undefined} page="names" />
              </void-rows>
            </void-section>
            <void-section>
              <void-section-head><h2>Not shared</h2></void-section-head>
              <void-rows>
                <More icon="people" title="People, agents and connections" caption="Others choose their own" page="connections" />
                <More icon="text" title="Requests" caption="With their files and comments" />
              </void-rows>
            </void-section>
          </>
        )}
      </Show>
      <Show when={unsent()}>
        <div class="flow-share-box" data-box="failed" role="alert">
          <Icon name="warning" />
          <span>Could not reach the store. Nothing was sent.</span>
          <void-actions>
            <void-button variant="outline" data-action="retry" disabled={working()} onClick={() => void goOn()}>Try again</void-button>
            <void-button variant="outline" data-action="download" onClick={download}>Download file</void-button>
          </void-actions>
        </div>
      </Show>
      <Problem />
      <div class="flow-share-end">
        <span>Next, sign in on the WorkFort Apps website.</span>
        <void-actions>
          <void-button variant="outline" data-action="cancel" disabled={working()} onClick={() => props.onBack()}>Cancel</void-button>
          <void-button variant="filled" data-action="continue" disabled={working() || !listing().name.trim()} onClick={() => void goOn()}>Continue</void-button>
        </void-actions>
      </div>
    </>
  );

  const Names = () => (
    <>
      <BackToShare />
      <Head title="Names in your texts" text="These texts will be public. Choose what replaces each name." />
      <Show when={found().length > 0}>
        <void-rows data-names="">
          <For each={found()}>
            {(f) => (
              <void-row data-name={f.name}>
                <void-row-text>
                  <span>{f.name}</span>
                  <span data-void-type="caption">
                    <For each={excerptParts(sentenceOfName(f), f.name)}>
                      {(part) => <Show when={part.name} fallback={part.text}><mark class="flow-share-name">{part.text}</mark></Show>}
                    </For>
                  </span>
                </void-row-text>
                <div class="flow-share-control">
                  <Choice
                    name="replacement"
                    label={f.name}
                    value={writes(f) ? ELSE : chosenFor(f)}
                    options={[...choicesFor(f, bundle()!).slice(0, -1), { value: ELSE, label: 'Write something else' }, { value: f.name, label: 'Keep the name' }]}
                    onChoose={(v) => choose(f, v)}
                  />
                  <Show when={writes(f)}>
                    <void-input aria-label={`Write something else: ${f.name}`} value={untrack(() => names().get(f.name)) ?? ''} ref={listen('void-input', (e: Event) => { setWriting((s) => new Set(s).add(f.name)); chooseName(f.name, eventValue(e)); })}></void-input>
                  </Show>
                </div>
              </void-row>
            )}
          </For>
        </void-rows>
      </Show>
      <void-section>
        <void-section-head><h2>All texts</h2></void-section-head>
        <void-rows data-texts="">
          <For each={mainGroups()}>
            {(g) => <More icon={g.agent ? 'agent' : 'text'} title={g.title} caption={g.caption} badge={namesOf(g) ? count(namesOf(g), 'name') : undefined} page="names" text={g.id} />}
          </For>
          <Show when={otherGroups().length > 0}>
            <More icon="steps" title="Other texts" caption={`${count(otherGroups().reduce((n, g) => n + g.fields.length, 0), 'name')} of steps, buttons and fields`} page="names" text={OTHER} />
          </Show>
        </void-rows>
      </void-section>
      <Problem />
      <End />
    </>
  );

  const Text = (p: { group: TextGroup }) => (
    <>
      <Back href={props.pageHref('names')} onBack={() => leaveTo('names')}>Names in your texts</Back>
      <Head title={p.group.title} text={p.group.caption} />
      <void-rows><For each={p.group.fields}>{(f) => <Editor field={f} />}</For></void-rows>
      <Problem />
      <End page="names" />
    </>
  );

  const Example = (p: { group: TextGroup }) => (
    <>
      <Back href={props.pageHref('screens')} onBack={() => leaveTo('screens')}>Screens</Back>
      <Head title={untrack(() => replaceNames(p.group.title, chosen()))} />
      <void-rows><For each={p.group.fields}>{(f) => <Editor field={f} />}</For></void-rows>
      <Problem />
      <End page="screens" />
    </>
  );

  const Others = () => (
    <>
      <Back href={props.pageHref('names')} onBack={() => leaveTo('names')}>Names in your texts</Back>
      <Head title="Other texts" />
      <For each={otherParts()}>
        {(p) => (
          <void-section>
            <void-section-head><h2>{p.title}</h2></void-section-head>
            <void-rows><For each={p.groups.flatMap((g) => g.fields.map((f) => ({ ...f, label: g.fields.length > 1 ? `${g.title}: ${f.label}` : g.title })))}>{(f) => <Editor field={f} />}</For></void-rows>
          </void-section>
        )}
      </For>
      <Problem />
      <End page="names" />
    </>
  );

  const Detail = (p: { page: Exclude<SharePage, 'names'> }) => (
    <>
      <BackToShare />
      <Head title={TITLES[p.page]} text={p.page === 'connections' ? 'Others choose their own' : p.page === 'effects' ? 'Nothing starts until it is set up.' : undefined} />
      <Show when={p.page === 'screens'}>
        <WorkflowPreview bundle={sent()!} />
        <Show when={examples().length > 0}>
          <void-section>
            <void-section-head><h2>Examples</h2></void-section-head>
            <void-rows data-examples="">
              <For each={examples()}>
                {(g) => <More title={replaceNames(g.title, chosen())} caption={replaceNames(g.caption, chosen())} page="screens" text={g.id} />}
              </For>
            </void-rows>
          </void-section>
        </Show>
      </Show>
      <Show when={p.page === 'steps'}>
        <void-rows>
          <For each={stepsOf(sent()!)}>
            {(s, i) => (
              <void-row>
                <span class="flow-share-number" aria-hidden="true">{i() + 1}</span>
                <void-row-text>
                  <span>{s.name}</span>
                  <Show when={s.approval}>
                    {(a) => (
                      <>
                        <span>{count(a().count, 'approval')}: {a().who}</span>
                        <Show when={a().rules.length > 0}><span class="flow-share-muted">{a().rules.join('. ')}.</span></Show>
                        <Show when={a().rejected}><span class="flow-share-muted">If declined: {a().rejected}</span></Show>
                      </>
                    )}
                  </Show>
                  <Show when={s.timed !== undefined}><span class="flow-share-muted">{withWho(sentenceOf('timed_wake'), s.timed)}</span></Show>
                  <For each={s.moves}>
                    {(m) => (
                      <>
                        <span>{m.name} <span class="flow-share-muted">→ {m.to}</span>{m.who ? `: ${m.who}` : ''}</span>
                        <Show when={m.condition}><span class="flow-share-muted">Has a condition</span></Show>
                        <For each={m.effects}>
                          {(e) => (
                            <>
                              <span class="flow-share-muted">{withWho(sentenceOf(e.action), e.who)}</span>
                              <Show when={e.text}>{(t) => <span class="flow-share-quote">{readable(t())}</span>}</Show>
                            </>
                          )}
                        </For>
                      </>
                    )}
                  </For>
                </void-row-text>
              </void-row>
            )}
          </For>
        </void-rows>
        <Show when={sent()!.starterRules.length > 0}>
          <void-section>
            <void-section-head><h2>Suggested rules</h2></void-section-head>
            <void-rows>
              <For each={rulesOf(sent()!)}>
                {(r) => (
                  <void-row>
                    <void-row-text>
                      <span>{r.name}</span>
                      <span>{r.when}</span>
                      <For each={r.actions}>{(a) => <span class="flow-share-muted">{sentenceOf(a)}</span>}</For>
                    </void-row-text>
                  </void-row>
                )}
              </For>
            </void-rows>
          </void-section>
        </Show>
      </Show>
      <Show when={p.page === 'effects'}>
        <void-rows>
          <For each={abilitiesOf(sent()!)}>
            {(a) => (
              <void-row data-ability={a.action}>
                <span class="flow-share-effect" data-careful={a.careful ? '' : undefined}><Icon name={signOf(a.action)} /></span>
                <void-row-text>
                  <span>{a.sentence}</span>
                  <span data-void-type="caption">{a.where}</span>
                </void-row-text>
              </void-row>
            )}
          </For>
        </void-rows>
      </Show>
      <Show when={p.page === 'connections'}>
        <void-rows>
          <For each={sent()!.slots}>
            {(s) => (
              <void-row data-slot-key={s.key}>
                <void-row-text>
                  <span>{s.label || s.key}</span>
                  <span data-void-type="caption">{slotKind(s.kind)}</span>
                </void-row-text>
              </void-row>
            )}
          </For>
          <For each={leftOut(shown()!.leftOut).own}>
            {(name) => <void-row data-left-out=""><void-row-text><span>{name}</span></void-row-text></void-row>}
          </For>
        </void-rows>
        <Show when={leftOut(shown()!.leftOut).also.length > 0}>
          <void-section data-also-left-out="">
            <void-section-head><h2>Also left out</h2></void-section-head>
            <void-rows>
              <For each={leftOut(shown()!.leftOut).also}>
                {(a) => (
                  <void-row>
                    <void-row-text>
                      <span>{a.name}</span>
                      <Show when={a.caption}><span data-void-type="caption">{a.caption}</span></Show>
                    </void-row-text>
                  </void-row>
                )}
              </For>
            </void-rows>
          </void-section>
        </Show>
      </Show>
    </>
  );

  return (
    <div class="flow-share">
      <Show
        when={loaded()}
        fallback={
          <Show
            when={loaded.error && !loaded.loading}
            fallback={
              <void-stack gap="tight">
                <void-skeleton shape="text" />
                <void-skeleton shape="text" />
                <void-skeleton shape="text" />
              </void-stack>
            }
          >
            <Back href={props.backHref} onBack={() => props.onBack()}>Boards</Back>
            <void-alert color="error" data-error="load">
              <void-alert-description>{errorText(loaded.error)}</void-alert-description>
              <void-alert-actions><void-button variant="outline" onClick={() => void refetch()}>Try again</void-button></void-alert-actions>
            </void-alert>
          </Show>
        }
      >
        <Show when={props.page} keyed fallback={<Start />}>
          {(page) => (
            <Show when={page === 'names'} fallback={
              <Show when={openExample()?.id} keyed fallback={<Detail page={page as Exclude<SharePage, 'names'>} />}>
                {(id) => <Example group={untrack(examples).find((g) => g.id === id)!} />}
              </Show>
            }>
              <Show when={props.text === OTHER && groups().length > 0 ? OTHER : openGroup()?.id} keyed fallback={<Names />}>
                {(id) => (id === OTHER ? <Others /> : <Text group={untrack(groups).find((g) => g.id === id)!} />)}
              </Show>
            </Show>
          )}
        </Show>
      </Show>
    </div>
  );
}
