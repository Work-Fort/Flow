// SPDX-License-Identifier: Apache-2.0
// Client-side interpretation of the opaque `ui_config` objects stored on
// templates and instances. Flow's backend never inspects these; every key
// here is optional and unknown keys are ignored.

export type FieldHintType = 'string' | 'string_list' | 'enum' | 'boolean' | 'number' | 'markdown';

export const FIELD_HINT_TYPES: readonly FieldHintType[] = ['string', 'string_list', 'enum', 'boolean', 'number', 'markdown'];

export interface FieldHint {
  key: string;
  type: FieldHintType;
  label?: string;
  description?: string;
  options?: string[];
  required?: boolean;
}

/** A value of the strip at the top of the quick view. */
export interface QuickViewFact {
  key: string;
  label?: string;
}

/** Whom the item is about, above the strip. Both are keys, as in `facts`. */
export interface QuickViewPerson {
  name: string;
  role?: string;
}

export const QUICK_VIEW_BLOCK_TYPES = ['text', 'pictures', 'checklist', 'progress', 'files', 'links', 'response'] as const;
export type QuickViewBlockType = (typeof QUICK_VIEW_BLOCK_TYPES)[number];

/** One part of the quick view's middle, in the order given. */
export interface QuickViewBlock {
  type: QuickViewBlockType;
  /** What `text`, `checklist` and `progress` show: `description` or a `fields` key. */
  key?: string;
  label?: string;
  /** The value of `progress` that means done. Without it a number is a percentage. */
  max?: number;
}

/** What the quick view shows; a part left out is the standard one. */
export interface QuickViewConfig {
  person?: QuickViewPerson;
  facts?: QuickViewFact[];
  blocks?: QuickViewBlock[];
}

export const MAX_QUICK_VIEW_FACTS = 4;

export interface UIConfig {
  default_view?: string;
  views?: string[];
  card_fields?: string[];
  table_columns?: string[];
  collapsed_steps?: string[];
  field_hints?: FieldHint[];
  quick_view?: QuickViewConfig;
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

function stringList(v: unknown): string[] | undefined {
  if (!Array.isArray(v)) return undefined;
  const out = v.filter((x): x is string => typeof x === 'string' && x.trim() !== '').map((x) => x.trim());
  return out;
}

function normalizeHint(key: string, raw: unknown): FieldHint | null {
  if (!key.trim()) return null;
  const obj = isRecord(raw) ? raw : typeof raw === 'string' ? { type: raw } : {};
  const type = FIELD_HINT_TYPES.includes(obj.type as FieldHintType) ? (obj.type as FieldHintType) : 'string';
  const hint: FieldHint = { key: key.trim(), type };
  if (typeof obj.label === 'string') hint.label = obj.label;
  if (typeof obj.description === 'string') hint.description = obj.description;
  const options = stringList(obj.options);
  if (options) hint.options = options;
  if (typeof obj.required === 'boolean') hint.required = obj.required;
  return hint;
}

/**
 * Normalizes `field_hints`, accepting either an array of `{key, type, ...}`
 * or a map of `key -> {type, ...}` (or `key -> "type"`).
 */
export function parseFieldHints(raw: unknown): FieldHint[] | undefined {
  const out: FieldHint[] = [];
  if (Array.isArray(raw)) {
    for (const entry of raw) {
      if (isRecord(entry) && typeof entry.key === 'string') {
        const h = normalizeHint(entry.key, entry);
        if (h) out.push(h);
      }
    }
  } else if (isRecord(raw)) {
    for (const [key, value] of Object.entries(raw)) {
      const h = normalizeHint(key, value);
      if (h) out.push(h);
    }
  } else {
    return undefined;
  }
  return out;
}

const text = (v: unknown): string | undefined => (typeof v === 'string' && v.trim() ? v.trim() : undefined);

/** Blocks about the item as a whole: a second one would only repeat the first. */
const ONCE: readonly QuickViewBlockType[] = ['pictures', 'files', 'links', 'response'];

/** Parses `quick_view`. Entries it does not know are left out, and a part without any entry is not set. */
export function parseQuickView(raw: unknown): QuickViewConfig | undefined {
  if (!isRecord(raw)) return undefined;
  const facts: QuickViewFact[] = [];
  for (const entry of Array.isArray(raw.facts) ? raw.facts : []) {
    const obj: Record<string, unknown> = isRecord(entry) ? entry : { key: entry };
    const key = text(obj.key);
    if (key && !facts.some((f) => f.key === key)) facts.push({ key, label: text(obj.label) });
  }
  const blocks: QuickViewBlock[] = [];
  for (const entry of Array.isArray(raw.blocks) ? raw.blocks : []) {
    const obj: Record<string, unknown> = isRecord(entry) ? entry : { type: entry };
    const type = QUICK_VIEW_BLOCK_TYPES.find((t) => t === obj.type);
    if (!type) continue;
    const label = text(obj.label);
    if (ONCE.includes(type)) {
      if (!blocks.some((b) => b.type === type)) blocks.push({ type, label });
      continue;
    }
    const key = text(obj.key);
    if (!key) continue;
    const max = type === 'progress' && typeof obj.max === 'number' && obj.max > 0 ? obj.max : undefined;
    blocks.push({ type, key, label, max });
  }
  const out: QuickViewConfig = {};
  const person = isRecord(raw.person) ? raw.person : {};
  const name = text(person.name);
  if (name) out.person = { name, role: text(person.role) };
  if (facts.length > 0) out.facts = facts.slice(0, MAX_QUICK_VIEW_FACTS);
  if (blocks.length > 0) out.blocks = blocks;
  return out.person || out.facts || out.blocks ? out : undefined;
}

/** Parses an opaque ui_config value; anything malformed yields `{}`. */
export function parseUIConfig(raw: unknown): UIConfig {
  let value = raw;
  if (typeof value === 'string') {
    try {
      value = JSON.parse(value);
    } catch {
      return {};
    }
  }
  if (!isRecord(value)) return {};
  const cfg: UIConfig = {};
  if (typeof value.default_view === 'string' && value.default_view.trim()) cfg.default_view = value.default_view.trim();
  const views = stringList(value.views);
  if (views) cfg.views = views;
  const cardFields = stringList(value.card_fields);
  if (cardFields) cfg.card_fields = cardFields;
  const tableColumns = stringList(value.table_columns);
  if (tableColumns) cfg.table_columns = tableColumns;
  const collapsed = stringList(value.collapsed_steps);
  if (collapsed) cfg.collapsed_steps = collapsed;
  const hints = parseFieldHints(value.field_hints);
  if (hints) cfg.field_hints = hints;
  const quickView = parseQuickView(value.quick_view);
  if (quickView) cfg.quick_view = quickView;
  return cfg;
}

/**
 * Merges ui_config layers; earlier layers win key by key
 * (pass instance first, template second).
 */
export function mergeUIConfig(...layers: UIConfig[]): UIConfig {
  const out: UIConfig = {};
  for (const layer of [...layers].reverse()) {
    Object.assign(out, Object.fromEntries(Object.entries(layer).filter(([, v]) => v !== undefined)));
  }
  return out;
}

export interface ViewResolutionInput {
  userChoice?: string | null;
  instance: UIConfig;
  template: UIConfig;
  stepCount: number;
  isRegistered: (id: string) => boolean;
}

/**
 * Resolves the active view (#flow#4448): explicit user toggle ->
 * instance.ui_config -> template.ui_config -> default (`kanban` when the
 * template has >= 2 steps, else `list`). Unregistered IDs fall through,
 * and the final fallback is always `list`.
 */
export function resolveView(input: ViewResolutionInput): string {
  const fallbackDefault = input.stepCount >= 2 ? 'kanban' : 'list';
  const candidates = [input.userChoice, input.instance.default_view, input.template.default_view, fallbackDefault];
  for (const c of candidates) {
    if (c && input.isRegistered(c)) return c;
  }
  return 'list';
}
