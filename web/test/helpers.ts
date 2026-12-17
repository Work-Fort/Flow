// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { vi } from 'vitest';

export interface Call {
  method: string;
  url: string;
  body?: unknown;
}

type Handler = (call: Call) => { status?: number; body?: unknown } | undefined;

/** Stubs global fetch with a route handler and records every call. */
export function mockFetch(handler: Handler) {
  const calls: Call[] = [];
  const fn = vi.fn().mockImplementation((url: string, init?: RequestInit) => {
    const call: Call = {
      method: init?.method ?? 'GET',
      url,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    };
    calls.push(call);
    const res = handler(call) ?? { status: 404, body: { detail: 'not found' } };
    const status = res.status ?? 200;
    return Promise.resolve(new Response(status === 204 ? null : JSON.stringify(res.body ?? {}), { status }));
  });
  vi.stubGlobal('fetch', fn);
  return calls;
}

export const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));

export function input(el: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement, value: string) {
  el.value = value;
  el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }));
  // Solid 2 batches writes until the next microtask; apply them now.
  flush();
}

export function click(el: Element | null | undefined) {
  if (!el) throw new Error('element not found');
  el.dispatchEvent(new MouseEvent('click', { bubbles: true }));
  flush();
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
