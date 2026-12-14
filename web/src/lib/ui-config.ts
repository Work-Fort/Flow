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

export interface UIConfig {
  default_view?: string;
  views?: string[];
  card_fields?: string[];
  table_columns?: string[];
  collapsed_steps?: string[];
  field_hints?: FieldHint[];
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
