// SPDX-License-Identifier: Apache-2.0
// Sharing a workflow: its texts, the names in them and what replaces those.
// Nothing here is kept in the browser. What the person chose is a draft in Flow.
import { ExportTextFindingKind, WorkflowBundleSchema, type ExportTextFinding, type ExportTextReplacement, type WorkflowBundle } from '@workfort/proto';
import { decodeWire } from './wire';
import { eventName, instructionsOf, sentenceOf } from './workflow-facts';

/** A replacement as it is sent, without the parts of a message. */
export type Replacement = Pick<ExportTextReplacement, 'location' | 'matchedText' | 'replacement'>;

/** One text of a workflow that a person may have written. */
export interface SharedText {
  /** Its path in the bundle, such as `steps[0].timed_wake.prompt`. */
  location: string;
  text: string;
}

/** Where a value has a fixed meaning. The server refuses a change there, too. */
const FIXED = /(^|[._])(key|slot|step|kind|type|action|transition|on|mode|item|from|to|fields?|view)$|(_slots|views|fields|_columns|_steps)\[\d+\]$/;
/** Times and the like: they can be changed, but nobody writes a name there. */
const SETTINGS = /(^|\.)(schedule|cooldown|after|default_time_utc|priority)$/;
/** Their keys are the author's, so a value is a text whatever its key is. */
const MAPS = new Set(['vars', 'fields']);

/** Goes through the texts of a bundle and puts back what `visit` makes of each. */
function eachText(bundle: unknown, visit: (location: string, text: string) => string): void {
  const walk = (parent: Record<string, unknown>, key: string, at: string, always = false) => {
    const value = parent[key];
    if (typeof value === 'string') {
      if (value && (always || (!FIXED.test(at) && !SETTINGS.test(at)))) parent[key] = visit(at, value);
    } else if (Array.isArray(value)) {
      for (const i of value.keys()) walk(value as never, String(i), `${at}[${i}]`);
    } else if (value && typeof value === 'object') {
      const map = MAPS.has(key);
      for (const k of Object.keys(value)) walk(value as Record<string, unknown>, k, at ? `${at}.${k}` : k, map);
    }
  };
  walk({ '': bundle }, '', '');
}

/** The texts of a bundle, which is given as its canonical JSON. */
export function textsOf(canonicalBundle: string): SharedText[] {
  const out: SharedText[] = [];
  eachText(JSON.parse(canonicalBundle), (location, text) => {
    out.push({ location, text });
    return text;
  });
  return out;
}

/** The bundle as it will be sent: with every name replaced as chosen. */
export function withNames(canonicalBundle: string, names: ReadonlyMap<string, string>): WorkflowBundle {
  const bundle: unknown = JSON.parse(canonicalBundle);
  eachText(bundle, (_, text) => replaceNames(text, names));
  return decodeWire(WorkflowBundleSchema, bundle);
}

const escapeRE = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

/**
 * `text` with every name replaced as chosen. A longer name goes before one
 * inside it. What already is a replacement stays, so a text can go through twice.
 */
export function replaceNames(text: string, names: ReadonlyMap<string, string>): string {
  if (names.size === 0) return text;
  const all = [...new Set([...names.keys(), ...names.values()])].filter(Boolean).sort((a, b) => b.length - a.length);
  // A removed name takes the space before it along.
  return text
    .replace(new RegExp(all.map(escapeRE).join('|'), 'g'), (found) => (names.has(found) ? names.get(found) || '\0' : found))
    .replace(/^\0+ ?| ?\0+/g, '');
}

/** The changes to send: each text that is different, once and as a whole. */
export function replacementsFor(originals: readonly SharedText[], edits: ReadonlyMap<string, string>, names: ReadonlyMap<string, string>): Replacement[] {
  return originals.flatMap(({ location, text }) => {
    const replacement = replaceNames(edits.get(location) ?? text, names);
    return replacement === text ? [] : [{ location, matchedText: text, replacement }];
  });
}

/** The stored edits that still fit. One of a text that was changed since is dropped. */
export function editsFrom(stored: readonly Replacement[], originals: readonly SharedText[]): Map<string, string> {
  const now = new Map(originals.map((o) => [o.location, o.text]));
  return new Map(stored.filter((r) => now.get(r.location) === r.matchedText).map((r) => [r.location, r.replacement]));
}

/** A name that was found, and everywhere it is. */
export interface FoundName {
  name: string;
  first: ExportTextFinding;
  locations: string[];
}

export function namesIn(findings: readonly ExportTextFinding[]): FoundName[] {
  const found = new Map<string, FoundName>();
  for (const f of findings) {
    const known = found.get(f.matchedText);
    if (known) known.locations.push(f.location);
    else found.set(f.matchedText, { name: f.matchedText, first: f, locations: [f.location] });
  }
  return [...found.values()];
}

export interface NameChoice {
  /** What is written instead. The name itself: it is kept. */
  value: string;
  label: string;
}

const CHAT_CHANNEL: NameChoice = { value: 'the chat channel', label: 'The chat channel' };

/** What can take the place of a name: a step that somebody decides, a role, the channel. */
export function choicesFor({ name, first }: FoundName, bundle: WorkflowBundle): NameChoice[] {
  const slot = bundle.slots.find((s) => s.key === first.suggestedSlotKey);
  const out: NameChoice[] = [];
  const add = (c: NameChoice) => { if (c.value !== name && !out.some((o) => o.value === c.value)) out.push(c); };
  for (const s of bundle.steps) if (s.approval) add({ value: s.name, label: s.name });
  for (const s of bundle.slots) if (s.kind === 'role' || s.kind === 'agent') add({ value: s.label || s.key, label: s.label || s.key });
  if (slot && slot.kind !== 'channel') add({ value: slot.label || slot.key, label: slot.label || slot.key });
  add(CHAT_CHANNEL);
  return [...out, { value: name, label: 'Keep the name' }];
}

/** What is shown as chosen before the person decides. */
export function suggestionFor({ name, first }: FoundName, bundle: WorkflowBundle): string {
  if (first.kind === ExportTextFindingKind.CHANNEL) return CHAT_CHANNEL.value;
  const slot = bundle.slots.find((s) => s.key === first.suggestedSlotKey);
  if (!slot) return name;
  const gate = bundle.steps.find((s) => s.approval?.approverRoleSlot === slot.key);
  return gate?.name ?? (slot.label || slot.key);
}

/** The sentence with a name in it; undefined if it isn't there or is too long to show. */
export function sentenceWith(text: string, name: string): string | undefined {
  const at = text.indexOf(name);
  if (at < 0) return undefined;
  const start = Math.max(0, ...[...text.slice(0, at).matchAll(/\n|[.!?](?=\s)/g)].map((m) => m.index + 1));
  const end = /\n|[.!?](?=\s|$)/.exec(text.slice(at + name.length));
  const sentence = text.slice(start, end ? at + name.length + end.index + 1 : undefined).trim();
  return sentence.length <= 240 ? sentence : undefined;
}

/** An excerpt in pieces, to mark the name in it. */
export function excerptParts(excerpt: string, name: string): { text: string; name: boolean }[] {
  return excerpt.split(name).flatMap((text, i) => [...(i ? [{ text: name, name: true }] : []), ...(text ? [{ text, name: false }] : [])]);
}

export interface TextField extends SharedText {
  label: string;
  /** The only values it can have. */
  options?: string[];
  /** Other places with the same text, which change with it. */
  also?: string[];
}

/** The texts of one thing, such as a step or a rule. */
export interface TextGroup {
  id: string;
  title: string;
  caption: string;
  /** Whether an agent is started with one of them. */
  agent: boolean;
  /** Whether it has sentences, and not only names of steps, buttons and fields. */
  prose: boolean;
  fields: TextField[];
}

const readableKey = (key: string) => key.replace(/[_-]+/g, ' ').replace(/^./, (c) => c.toUpperCase());

/** What a field is called on the page, by what it is for. */
function fieldLabel(location: string, bundle: WorkflowBundle, instructions: ReadonlySet<string>): string {
  if (instructions.has(location)) return 'What agents are told';
  const hook = /^hooks\[(\d+)\]/.exec(location);
  if (hook) return sentenceOf(bundle.hooks[Number(hook[1])]?.action ?? '');
  const last = location.slice(Math.max(location.lastIndexOf('.'), -1) + 1);
  if (/\.post\.text$/.test(location) || last === 'failure_notice') return sentenceOf('post_message');
  if (/\.gate_card\./.test(location)) return sentenceOf('gate_card');
  if (last === 'guard' || last === 'when') return 'Condition';
  if (last === 'label') return 'Name';
  const option = /^options\[(\d+)\]$/.exec(last);
  return option ? `Option ${Number(option[1]) + 1}` : readableKey(last.replace(/\[\d+\]$/, ''));
}

/** The description and every message. */
const PROSE = /^description$|^hooks\[\d+\]\.text$|\.(post\.text|failure_notice)$|\.(gate_card|create_item|content_blocks\[\d+\])\.(question|title|description|text)$/;

/** Every text that isn't an example, by what it belongs to: what agents are told comes first. */
export function textGroups(texts: readonly SharedText[], bundle: WorkflowBundle): TextGroup[] {
  const instructions = new Set(instructionsOf(bundle));
  const stepName = (key: string) => bundle.steps.find((s) => s.key === key)?.name ?? key;
  const groups = new Map<string, TextGroup>();
  for (const { location, text } of texts) {
    if (location === 'name' || location.startsWith('preview_screens[')) continue;
    const [, list = '', index = '0'] = /^([\w.]+?)\[(\d+)\]/.exec(location) ?? [];
    const i = Number(index);
    let id = list ? `${list}[${i}]` : 'description';
    let title = 'Description';
    let caption = '';
    if (list === 'steps') {
      title = bundle.steps[i]?.name ?? id;
      caption = 'Step';
    } else if (list === 'transitions' || list === 'hooks') {
      const key = list === 'hooks' ? bundle.hooks[i]?.transition : bundle.transitions[i]?.key;
      const at = bundle.transitions.findIndex((t) => t.key === key);
      const move = bundle.transitions[at];
      id = `transitions[${at}]`;
      title = move?.name ?? id;
      caption = move ? `${stepName(move.fromStep)} → ${stepName(move.toStep)}` : '';
    } else if (list === 'starter_rules') {
      const rule = bundle.starterRules[i];
      title = rule ? readableKey(rule.key) : id;
      caption = rule ? eventName(rule.on) : '';
    } else if (list === 'slots') {
      title = bundle.slots[i]?.label || id;
      caption = 'Others choose their own';
    } else if (list === 'ui_config.field_hints') {
      title = bundle.uiConfig?.fieldHints[i]?.label || readableKey(bundle.uiConfig?.fieldHints[i]?.key ?? id);
      caption = 'Field';
    } else if (list) {
      title = bundle.uiConfig?.contentBlocks[i]?.label || readableKey(list.slice(list.lastIndexOf('.') + 1));
    }
    const g = groups.get(id) ?? { id, title, caption, agent: false, prose: false, fields: [] };
    g.agent ||= instructions.has(location);
    g.prose ||= g.agent || PROSE.test(location);
    g.fields.push({ location, text, label: fieldLabel(location, bundle, instructions) });
    groups.set(id, g);
  }
  return [...groups.values()].sort((a, b) => Number(b.agent) - Number(a.agent));
}

/** What Flow writes in an example where it knows nothing better. */
const FILLER = /^Example (text|entry)$/;

/**
 * The examples in the screens. One that is in several screens is there once, with
 * all its places: Flow gives it the same title in each, which `originals` still has.
 */
export function exampleGroups(texts: readonly SharedText[], originals: readonly SharedText[], bundle: WorkflowBundle): TextGroup[] {
  const hints = new Map((bundle.uiConfig?.fieldHints ?? []).map((h) => [h.key, h]));
  const titles = new Map(originals.map((o) => [o.location, o.text]));
  const groups = new Map<string, TextGroup>();
  const fields = new Map<string, TextField>();
  for (const { location, text } of texts) {
    const at = /^(preview_screens\[(\d+)\]\.items\[(\d+)\])\.((?:fields\[(\d+)\])?.*)$/.exec(location);
    if (!at) continue;
    const [, item, screen, index, rest, field] = at;
    const title = titles.get(`${item}.title`) ?? item!;
    const g = groups.get(title) ?? { id: `example-${groups.size + 1}`, title: '', caption: '', agent: false, prose: false, fields: [] };
    groups.set(title, g);
    const key = field === undefined ? undefined : bundle.previewScreens[Number(screen)]?.items[Number(index)]?.fields[Number(field)]?.key;
    const place = `${g.id} ${key ?? ''} ${rest!.replace(/^fields\[\d+\]/, '')}`;
    const known = fields.get(place);
    if (known) {
      (known.also ??= []).push(location);
      continue;
    }
    const hint = key === undefined ? undefined : hints.get(key);
    const label = key === undefined ? readableKey(rest!.replace(/\[\d+\]$/, '')) : hint?.label || readableKey(key);
    const made: TextField = { location, text, label, options: hint?.type === 'enum' ? hint.options : undefined };
    fields.set(place, made);
    if (rest === 'title') g.fields.unshift(made);
    else g.fields.push(made);
  }
  for (const g of groups.values()) {
    g.title = g.fields[0]?.text ?? '';
    g.caption = g.fields.slice(1).map((f) => f.text).filter((t) => t && !FILLER.test(t)).join(', ');
  }
  return [...groups.values()];
}

/** What a slot of the workflow is filled with. */
const SLOT_KINDS: Record<string, string> = { role: 'People', agent: 'Agent', channel: 'Channel in Chat', job: 'Job in Compute' };
export const slotKind = (kind: string) => SLOT_KINDS[kind] ?? kind;

/** What others choose for themselves, by its place in the template. Undefined: a slot has taken its place. */
function ownName(part: string): string | undefined {
  if (/\.(approver_role_id|agent_id)$|\.required_role_id$/.test(part)) return undefined;
  if (part === 'team_id') return 'Team';
  if (part === 'project_id') return 'Project';
  if (part === 'integration_configs' || /\.(config|subject)$/.test(part)) return 'Connections to other services';
  if (part === 'lead' || part === 'role_mappings' || /\.(allowed_approvers|mentions|for)$/.test(part)) return 'People and agents';
  return 'Other boards';
}

/** What nobody chooses, by its place in the template. */
const ALSO_LEFT_OUT: { part: RegExp; name: string; caption?: string }[] = [
  { part: /^protected$/, name: 'Protection' },
  { part: /^(rules|integration_hooks)(\[\d+\])?$/, name: 'Some rules', caption: "Turned off or can't be shared" },
  { part: /^ui_config$/, name: 'Layout of the fields', caption: "Can't be shared" },
];

/** What isn't shared and has no slot, each kind once: what others choose, and the rest. */
export function leftOut(parts: readonly { part: string }[]) {
  const also = ALSO_LEFT_OUT.filter((a) => parts.some(({ part }) => a.part.test(part)));
  const own = parts.filter(({ part }) => !ALSO_LEFT_OUT.some((a) => a.part.test(part)));
  return { own: [...new Set(own.flatMap(({ part }) => ownName(part) ?? []))], also };
}

export const count = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

/** The address of a store without a slash at its end; undefined for one that isn't safe. */
export function storeBase(url: string): string | undefined {
  try {
    const u = new URL(url);
    const local = u.hostname === 'localhost' || u.hostname === '127.0.0.1';
    if ((u.protocol !== 'https:' && !(local && u.protocol === 'http:')) || u.username || u.password) return undefined;
    return `${u.origin}${u.pathname}`.replace(/\/+$/, '');
  } catch {
    return undefined;
  }
}

/** Where the person goes on. It is built from the approved store, never from what the store answers. */
export function handoffUrl(store: string, token: string): string | undefined {
  return /^[A-Za-z0-9_-]{43}$/.test(token) ? `${store}/submit-workflow#handoff=${token}` : undefined;
}
