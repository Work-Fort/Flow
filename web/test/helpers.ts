// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { vi } from 'vitest';

export interface Call {
  method: string;
  url: string;
  body?: unknown;
}

type Handler = (call: Call) => { status?: number; body?: unknown } | undefined;

function parseBody(body: BodyInit | null | undefined): unknown {
  if (!body) return undefined;
  if (typeof body !== 'string') return body; // FormData, Blob, …
  try {
    return JSON.parse(body);
  } catch {
    return body;
  }
}

/** Stubs global fetch with a route handler and records every call. */
export function mockFetch(handler: Handler) {
  const calls: Call[] = [];
  const fn = vi.fn().mockImplementation((url: string, init?: RequestInit) => {
    const call: Call = {
      method: init?.method ?? 'GET',
      url,
      body: parseBody(init?.body),
    };
    calls.push(call);
    const res = handler(call) ?? { status: 404, body: { detail: 'not found' } };
    const status = res.status ?? 200;
    return Promise.resolve(new Response(status === 204 ? null : JSON.stringify(res.body ?? {}), { status }));
  });
  vi.stubGlobal('fetch', fn);
  return calls;
}

/** Stubs the clipboard, which jsdom lacks, and records what is written to it. */
export function stubClipboard(write: () => Promise<void> = () => Promise.resolve()) {
  const written: string[] = [];
  vi.stubGlobal('navigator', {
    clipboard: {
      writeText: (text: string) => {
        written.push(text);
        return write();
      },
    },
  });
  return written;
}

export const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));

/**
 * Sets a control's value as the user would. Native controls get a native
 * `input`/`change` event; `<void-*>` controls (not registered under jsdom)
 * get the `void-input` and `void-change` CustomEvents they fire in a browser.
 */
export function input(el: Element | null | undefined, value: string) {
  if (!el) throw new Error('element not found');
  (el as HTMLInputElement).value = value;
  if (el.tagName.startsWith('VOID-')) {
    el.setAttribute('value', value);
    el.dispatchEvent(new CustomEvent('void-input', { bubbles: true, detail: { value } }));
    el.dispatchEvent(new CustomEvent('void-change', { bubbles: true, detail: { value } }));
  } else {
    el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }));
  }
  // Solid 2 batches writes until the next microtask; apply them now.
  flush();
}

/** Toggles a `<void-checkbox>` / `<void-switch>` (fires `void-change` with `checked`). */
export function check(el: Element | null | undefined, checked = true) {
  if (!el) throw new Error('element not found');
  (el as HTMLInputElement).checked = checked;
  if (checked) el.setAttribute('checked', '');
  else el.removeAttribute('checked');
  el.dispatchEvent(new CustomEvent('void-change', { bubbles: true, detail: { value: 'on', checked } }));
  flush();
}

/** Selects a value of a `<void-segmented-control>` / `<void-toggle-group>` (fires `void-change`). */
export function choose(el: Element | null | undefined, value: string) {
  if (!el) throw new Error('element not found');
  el.setAttribute('value', value);
  el.dispatchEvent(new CustomEvent('void-change', { bubbles: true, detail: { value } }));
  flush();
}

/** Clicks a control; an item of a `<void-dropdown-menu>` is chosen instead (fires `void-select`). */
export function click(el: Element | null | undefined) {
  if (!el) throw new Error('element not found');
  if (el.tagName === 'VOID-DROPDOWN-MENU-ITEM') {
    if (!el.hasAttribute('disabled')) el.dispatchEvent(new CustomEvent('void-select', { bubbles: true, detail: { value: el.getAttribute('value') } }));
    flush();
    return;
  }
  el.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
  flush();
}

const CONTROL = 'void-button, void-select, void-input, void-combobox, void-segmented-control, void-switch, void-nav-menu, void-nav-links > a';

/**
 * The rows of controls under `root` that show more than `max` of them. What a
 * closed menu or popover holds is not on the row; its trigger is.
 */
export function crowdedRows(root: Element, max = 4): string[] {
  const rows = root.querySelectorAll('void-toolbar, void-actions, void-nav-bar, void-page-head, void-section-head, void-row, void-drawer-actions');
  return Array.from(rows).flatMap((row) => {
    const folded = (c: Element) => {
      const panel = c.closest('void-dropdown-menu-content, void-popover-content, void-nav-menu-content');
      return !!panel && row.contains(panel);
    };
    const shown = Array.from(row.querySelectorAll(CONTROL)).filter((c) => !folded(c));
    return shown.length > max ? [`${row.tagName.toLowerCase()}: ${shown.map((c) => c.getAttribute('data-action') ?? c.tagName.toLowerCase()).join(', ')}`] : [];
  });
}

export const template = {
  id: 'tpl_1',
  name: 'SDLC',
  description: '',
  version: 1,
  ui_config: null,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  steps: [
    { id: 'stp_review', template_id: 'tpl_1', key: 'review', name: 'Review', type: 'gate', position: 2 },
    { id: 'stp_todo', template_id: 'tpl_1', key: 'todo', name: 'To Do', type: 'task', position: 0 },
    { id: 'stp_doing', template_id: 'tpl_1', key: 'doing', name: 'Doing', type: 'task', position: 1 },
  ],
  transitions: [
    { id: 'trn_start', template_id: 'tpl_1', key: 'start', name: 'Start', from_step_id: 'stp_todo', to_step_id: 'stp_doing' },
    { id: 'trn_submit', template_id: 'tpl_1', key: 'submit', name: 'Submit', from_step_id: 'stp_doing', to_step_id: 'stp_review' },
  ],
};

export const instance = {
  id: 'ins_1',
  template_id: 'tpl_1',
  template_version: 1,
  team_id: 'team',
  project_id: 'prj_1',
  name: 'flow-sdlc',
  status: 'active',
  ui_config: null as unknown,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
};

export function workItem(over: Record<string, unknown> = {}) {
  return {
    id: 'wi_1',
    instance_id: 'ins_1',
    title: 'Fix bug',
    description: 'desc',
    current_step_id: 'stp_todo',
    priority: 'normal',
    fields: { requirements: ['a', 'b'], ad_hoc: 'x' },
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-02T00:00:00Z',
    ...over,
  };
}

export function milestone(over: Record<string, unknown> = {}) {
  return {
    id: 'ms_1',
    key: 'beta',
    name: 'Beta',
    description: '',
    scope_type: 'project',
    scope_id: 'prj_1',
    status: 'active',
    position: 1,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...over,
  };
}

/** Template whose middle step is the guarded `in_progress` step. */
export const planningTemplate = {
  ...template,
  steps: [
    { id: 'stp_todo', template_id: 'tpl_1', key: 'todo', name: 'To Do', type: 'task', position: 0 },
    { id: 'stp_doing', template_id: 'tpl_1', key: 'in_progress', name: 'In Progress', type: 'task', position: 1 },
    { id: 'stp_review', template_id: 'tpl_1', key: 'review', name: 'Review', type: 'gate', position: 2 },
    { id: 'stp_done', template_id: 'tpl_1', key: 'done', name: 'Done', type: 'task', position: 3 },
  ],
  transitions: [
    { id: 'trn_start', template_id: 'tpl_1', key: 'start', name: 'Start', from_step_id: 'stp_todo', to_step_id: 'stp_doing' },
    { id: 'trn_submit', template_id: 'tpl_1', key: 'submit', name: 'Submit', from_step_id: 'stp_doing', to_step_id: 'stp_review' },
    { id: 'trn_merge', template_id: 'tpl_1', key: 'merge', name: 'Merge', from_step_id: 'stp_review', to_step_id: 'stp_done' },
  ],
};

/** Two ranked active milestones, one planned, one completed (project/org scopes). */
export const planningMilestones = [
  milestone({ id: 'ms_a1', key: 'ga', name: 'GA', position: 1 }),
  milestone({ id: 'ms_a2', key: 'polish', name: 'Polish', position: 2, scope_type: 'org', scope_id: 'default' }),
  milestone({ id: 'ms_p1', key: 'next', name: 'Next', status: 'planned', position: 1 }),
  milestone({ id: 'ms_c1', key: 'alpha', name: 'Alpha', status: 'completed', position: 0, completed_at: '2026-01-05T00:00:00Z' }),
];

/** Items across every band of the stack. */
export function planningItems() {
  return [
    workItem({ id: 'wi_a1', title: 'Ship API', milestone_id: 'ms_a1', bucket: 'backlog', rank: 1024, horizon: 'active', current_step_id: 'stp_doing' }),
    workItem({ id: 'wi_a1b', title: 'Write docs', milestone_id: 'ms_a1', bucket: 'backlog', rank: 2048, horizon: 'active' }),
    workItem({ id: 'wi_a2', title: 'Polish UI', milestone_id: 'ms_a2', bucket: 'backlog', rank: 1024, horizon: 'active', current_step_id: 'stp_review' }),
    workItem({ id: 'wi_p1', title: 'Plan v2', milestone_id: 'ms_p1', bucket: 'backlog', rank: 1024, horizon: 'planned', current_step_id: 'stp_doing' }),
    workItem({ id: 'wi_u1', title: 'Loose end', bucket: 'backlog', rank: 1024, horizon: 'unassigned' }),
    workItem({ id: 'wi_i1', title: 'Someday idea', bucket: 'icebox', rank: 1024, horizon: 'icebox' }),
  ];
}

/** A GET /v1/boards entry shaped like a migration board: 2 of 5 done, 1 superseded. */
export function board(over: Record<string, unknown> = {}) {
  const step = (key: string, name: string, phase: string, count: number) => ({ id: `stp_${key}`, key, name, type: 'task', phase, count });
  return {
    instance_id: 'ins_mig',
    instance_key: 'cluster-migration',
    name: 'Cluster Migration',
    status: 'active',
    project_id: 'prj_infra' as string | undefined,
    project_name: 'Infrastructure' as string | undefined,
    done: 2,
    total: 5,
    in_progress: 1,
    excluded: 1,
    steps: [
      step('requested', 'Requested', 'open', 0),
      step('queued', 'Queued', 'open', 2),
      step('in_progress', 'In Progress', 'in_progress', 1),
      step('done', 'Done', 'done', 2),
      step('declined', 'Declined or Superseded', 'excluded', 1),
    ],
    updated_at: '2026-01-05T00:00:00Z',
    ...over,
  };
}
