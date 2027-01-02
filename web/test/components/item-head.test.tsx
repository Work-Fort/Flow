// SPDX-License-Identifier: Apache-2.0
// The head of the work item detail: what the item waits for, the next move,
// and everything else in the "More actions" menu.
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { WorkItemDetail } from '../../src/components/work-item-detail';
import { primaryTransition } from '../../src/stores/templates';
import { click, crowdedRows, input, instance, mockFetch, stubClipboard, template, tick, workItem } from '../helpers';

const step = (id: string, type: string, position: number) => ({ id, template_id: 'tpl_1', key: id.slice(4), name: id.slice(4), type, position });
const move = (id: string, name: string, from: string, to: string) => ({ id, template_id: 'tpl_1', key: id.slice(4), name, from_step_id: from, to_step_id: to });
/** Not a delivery workflow: an incident, with many ways out of one step. */
const incident = {
  ...template,
  name: 'Incident',
  steps: [step('stp_reported', 'task', 0), step('stp_open', 'task', 1), step('stp_fixed', 'task', 2), step('stp_signoff', 'gate', 3), step('stp_end', 'task', 4)],
  transitions: [
    move('trn_reopen', 'Back to reported', 'stp_open', 'stp_reported'),
    move('trn_close', 'Close as duplicate', 'stp_open', 'stp_end'),
    move('trn_skip', 'Ask for sign-off', 'stp_open', 'stp_signoff'),
    move('trn_fix', 'Mark fixed', 'stp_open', 'stp_fixed'),
    move('trn_decline', 'Decline', 'stp_open', 'stp_end'),
    move('trn_end', 'Resolve', 'stp_signoff', 'stp_end'),
    move('trn_redo', 'Investigate again', 'stp_signoff', 'stp_open'),
  ],
} as unknown as typeof template;

interface Server {
  item?: Record<string, unknown>;
  gate?: Record<string, unknown>;
  worker?: string;
  onOpenItem?: (id: string) => void;
}

async function open(o: Server = {}) {
  const item = workItem({ current_step_id: 'stp_open', ...o.item });
  const calls = mockFetch((c) => {
    if (c.url === '/v1/items/wi_1') return { body: item };
    if (c.url === '/v1/items/wi_b1') return { body: workItem({ id: 'wi_b1', title: 'Fix the proxy' }) };
    if (c.url === '/v1/instances/ins_1') return { body: instance };
    if (c.url === '/v1/templates/tpl_1') return { body: incident };
    if (c.url === '/v1/items/wi_1/gate' && o.gate) return { body: o.gate };
    if (c.url === '/v1/items/wi_1/worker' && o.worker) return { body: { state: o.worker } };
    if (c.url === '/v1/items/wi_1/transition') return { body: { ...item, current_step_id: 'stp_fixed', updated_at: '2026-01-04T00:00:00Z' } };
    if (c.url.startsWith('/v1/items/wi_1/')) return { body: [] };
    return undefined;
  });
  const el = document.createElement('div');
  render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} onOpenItem={o.onOpenItem} />, el);
  await tick(40);
  return { el, calls };
}

const callout = (el: Element) => el.querySelector('[data-testid="callout"] void-banner-title')?.textContent;
const headButtons = (el: Element) => Array.from(el.querySelectorAll('[data-testid="head-actions"] void-button')).map((b) => b.textContent!.trim() || b.getAttribute('aria-label'));
const menu = (el: Element) => Array.from(el.querySelectorAll('[data-testid="head-actions"] void-dropdown-menu-item'));

afterEach(() => vi.unstubAllGlobals());

describe('work item callout', () => {
  it.each([
    ['a gate the caller may approve', { item: { current_step_id: 'stp_signoff' }, gate: { can_approve: true, can_reject: true } }, 'Needs your approval'],
    ['a gate someone else approves', { item: { current_step_id: 'stp_signoff' }, gate: {} }, 'Waiting for approval'],
    ['a gate, to a reader', { item: { current_step_id: 'stp_signoff', can_write: false }, gate: { can_approve: true } }, 'Waiting for approval'],
    ['one open blocker', { item: { blocked_by: ['wi_b1'] } }, 'Blocked by 1 open item'],
    ['several open blockers', { item: { blocked_by: ['wi_b1', 'wi_b2'] }, worker: 'running' }, 'Blocked by 2 open items'],
    ['a running worker', { worker: 'running' }, 'Worker running'],
    ['a worker that has ended', { worker: 'exited' }, undefined],
    ['a step with moves', {}, undefined],
    ['a step with moves, to a reader', { item: { can_write: false } }, undefined],
    ['the icebox', { item: { bucket: 'icebox' } }, undefined],
    ['the last step', { item: { current_step_id: 'stp_end' } }, undefined],
  ] as [string, Server, string | undefined][])('names %s', async (_, server, title) => {
    const { el } = await open(server);
    expect(callout(el)).toBe(title);
  });

  it('leaves the step to its badge', async () => {
    const { el } = await open({ worker: 'running' });
    const shown = Array.from(el.querySelectorAll('*')).filter((n) => n.children.length === 0 && n.textContent!.trim() === 'open');
    expect(shown.map((n) => n.getAttribute('data-testid'))).toEqual(['current-step']);
    expect(el.querySelector('[data-testid="callout"]')!.textContent).toBe('Worker running');
  });

  it('shows the ID as it is typed, in the monospace face', async () => {
    const { el } = await open();
    const id = el.querySelector<HTMLElement>('void-breadcrumbs [data-item-id]')!;
    expect(id.textContent).toBe('wi_1');
    expect(id.style.textTransform).toBe('none');
    expect(id.style.fontFamily).toBe('var(--void-font-mono)');
  });

  it('copies the ID in one click and says so for a moment', async () => {
    const copied = stubClipboard();
    const { el } = await open();
    const crumb = el.querySelector('void-breadcrumbs')!;
    const button = crumb.querySelector('button[data-action="copy-id"]')!;
    const result = crumb.querySelector<HTMLElement>('[role="status"]')!;
    vi.useFakeTimers();
    try {
      click(button);
      await vi.advanceTimersByTimeAsync(0);
      expect(copied).toEqual(['wi_1']);
      expect(result.textContent).toBe('Copied');
      // To the right of the ID, never over a title above or below it.
      expect(result.style.insetInlineStart || result.style.getPropertyValue('inset-inline-start')).toBe('100%');
      await vi.advanceTimersByTimeAsync(2000);
      expect(result.textContent).toBe('');
    } finally {
      vi.useRealTimers();
    }
  });

  it('does not claim a copy the browser refused', async () => {
    stubClipboard(() => Promise.reject(new Error('denied')));
    const { el } = await open();
    click(el.querySelector('void-breadcrumbs button[data-action="copy-id"]'));
    await tick();
    expect(el.querySelector('void-breadcrumbs [role="status"]')!.textContent).toBe('Could not copy');
  });

  it('names and opens the blockers; one the caller may not read keeps its ID', async () => {
    const opened: string[] = [];
    const { el } = await open({ item: { blocked_by: ['wi_b1', 'wi_b2'] }, onOpenItem: (id) => opened.push(id) });
    const links = el.querySelectorAll('[data-testid="callout"] a');
    expect(Array.from(links).map((a) => a.textContent)).toEqual(['Fix the proxy', 'wi_b2']);
    click(links[0]);
    expect(opened).toEqual(['wi_b1']);
  });
});

describe('work item head actions', () => {
  it('offers the nearest later step first and the destructive moves last', async () => {
    const { el, calls } = await open();
    expect(headButtons(el)).toEqual(['Mark fixed', 'More actions']);
    expect(el.querySelector('[data-action="more"]')!.getAttribute('aria-label')).toBe('More actions');
    expect(menu(el).map((i) => i.textContent)).toEqual([
      'Back to reported → reported',
      'Ask for sign-off → signoff',
      'Add a note',
      'Edit details',
      'Close as duplicate → end',
      'Decline → end',
    ]);
    expect(menu(el).filter((i) => i.hasAttribute('destructive'))).toHaveLength(2);
    click(menu(el)[1]);
    await tick();
    expect(calls.find((c) => c.url.endsWith('/transition'))!.body).toEqual({ transition_id: 'trn_skip' });
  });

  it('shows Approve, Reject and the menu at a gate', async () => {
    const { el } = await open({ item: { current_step_id: 'stp_signoff' }, gate: { can_approve: true, can_reject: true } });
    expect(headButtons(el)).toEqual(['Approve', 'Reject', 'More actions']);
    expect(menu(el).map((i) => i.getAttribute('data-action'))).toEqual(['transition', 'transition', 'add-note', 'edit']);
  });

  it('offers no decision at a gate to someone who may not take it', async () => {
    const { el } = await open({ item: { current_step_id: 'stp_signoff' }, gate: {} });
    expect(headButtons(el)).toEqual(['More actions']);
  });

  it('keeps every row to four controls, also while editing', async () => {
    const pr = { combine_repo: 'flow', combine_branch: 'b', base_branch: 'master', combine_pr_number: 1, github_pr_number: 2, github_pr_url: 'https://github.com/a/b/pull/2' };
    const { el } = await open({ item: { fields: pr } });
    expect(crowdedRows(el)).toEqual([]);
    click(el.querySelector('[data-action="edit"]'));
    expect(crowdedRows(el)).toEqual([]);
  });

  it('puts the head and callout before the description, and that before the metadata', async () => {
    const { el } = await open({ worker: 'running' });
    const order = ['head-actions', 'callout', 'description', 'summary'].map((id) => el.querySelector(`[data-testid="${id}"]`)!);
    for (let i = 1; i < order.length; i++) {
      expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    }
    const labels = Array.from(el.querySelectorAll('[data-testid="summary"] dt')).map((d) => d.textContent);
    expect(labels).toEqual(['Priority', 'Assignee', 'Milestone', 'Board', 'Project', 'Tags', 'Updated']);
  });

  it('sends a note with the primary move', async () => {
    const { el, calls } = await open();
    click(el.querySelector('[data-action="add-note"]'));
    input(el.querySelector('void-input[data-action="comment"]'), 'Cache flushed');
    click(el.querySelector('void-button[data-transition="trn_fix"]'));
    await tick();
    expect(calls.find((c) => c.url.endsWith('/transition'))!.body).toEqual({ transition_id: 'trn_fix', reason: 'Cache flushed' });
  });
});

describe('primaryTransition', () => {
  it('has none when every move is destructive, unless it is the only one', () => {
    const only = (...ids: string[]) => ({ ...incident, transitions: incident.transitions.filter((t) => ids.includes(t.id)) }) as never;
    expect(primaryTransition(only('trn_close', 'trn_decline'), 'stp_open')).toBeUndefined();
    expect(primaryTransition(only('trn_close'), 'stp_open')?.id).toBe('trn_close');
    expect(primaryTransition(only('trn_reopen', 'trn_close'), 'stp_open')?.id).toBe('trn_reopen');
  });
});
