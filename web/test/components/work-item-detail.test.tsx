// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { flush } from 'solid-js';
import { WorkItemDetail } from '../../src/components/work-item-detail';
import { BUSY_ATTR, BusyContext, createBusyTracker } from '../../src/lib/busy';
import { resetPrincipalsCache } from '../../src/stores/principals';
import { click, input, instance, mockFetch, template, tick, workItem } from '../helpers';

function routes(
  tmpl: unknown = template,
  patch?: (body: Record<string, unknown>) => { status?: number; body?: unknown },
  item: Record<string, unknown> = {},
  /** What someone else changed, seen from the second GET on. */
  elsewhere?: () => Record<string, unknown>
) {
  let current = workItem(item);
  let gets = 0;
  return mockFetch((c) => {
    if (c.url === '/v1/items/wi_1' && c.method === 'GET') {
      if (gets++ > 0 && elsewhere) current = { ...current, ...elsewhere() };
      return { body: current };
    }
    if (c.url === '/v1/projects/prj_1') return { body: { id: 'prj_1', name: 'Flow Project' } };
    if (c.url === '/v1/items/wi_1/reject') return { body: { ...current, current_step_id: 'stp_doing', updated_at: '2026-01-04T00:00:00Z' } };
    if (c.url === '/v1/items/wi_1' && c.method === 'PATCH') {
      const res = patch?.(c.body as Record<string, unknown>);
      if (res) return res;
      current = { ...current, ...(c.body as object), updated_at: '2026-01-03T00:00:00Z' };
      return { body: current };
    }
    if (c.url === '/v1/instances/ins_1') return { body: { ...instance, ui_config: { field_hints: { requirements: { type: 'string_list', label: 'Must have' } } } } };
    if (c.url === '/v1/templates/tpl_1') return { body: tmpl };
    if (c.url === '/v1/items/wi_1/history') return { body: [] };
    if (c.url === '/v1/items/wi_1/links') {
      return { body: [{ id: 'l1', work_item_id: 'wi_1', service_type: 'pull_request', adapter: 'combine', external_id: 'flow#12', url: 'https://example.test/pr/12' }] };
    }
    if (c.url === '/v1/items/wi_1/transition') {
      current = { ...current, current_step_id: 'stp_doing', updated_at: '2026-01-04T00:00:00Z' };
      return { body: current };
    }
    return undefined;
  });
}

async function mount() {
  const el = document.createElement('div');
  render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
  await tick();
  return el;
}

// A button in the head or an item of its menu.
const button = (el: Element, sel: string) => el.querySelector(sel);
// Solid 2 binds primitive custom-element props as attributes (the element
// class reflects them); <void-button> is not defined in jsdom.
const disabled = (el: Element | null) => !!el?.hasAttribute('disabled');

afterEach(() => vi.unstubAllGlobals());

describe('WorkItemDetail', () => {
  it('shows step name, outgoing transitions and links', async () => {
    routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-testid="current-step"]')!.textContent).toBe('To Do');
    expect(button(el, '[data-testid="head-actions"] void-button[data-transition="trn_start"]')!.textContent).toBe('Start');
    expect(el.querySelector('[data-testid="callout"]')).toBeNull();
    expect(button(el, '[data-transition="trn_submit"]')).toBeNull();
    expect(el.querySelector('a[href="https://example.test/pr/12"]')).not.toBeNull();
    expect(button(el, '[data-action="approve"]')).toBeNull();
  });

  it('links to the board of the item', async () => {
    routes();
    const el = document.createElement('div');
    const opened: string[] = [];
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} boardHref={(id) => `/forts/main/flow/b/${id}`} onOpenBoard={(id) => opened.push(id)} />, el);
    await tick();
    const link = el.querySelector('a[data-action="open-board"]')!;
    expect(link.textContent).toBe('flow-sdlc');
    expect(link.getAttribute('href')).toBe('/forts/main/flow/b/ins_1');
    click(link);
    expect(opened).toEqual(['ins_1']);
  });

  it('saves only changed core fields plus a fields_patch with expected_updated_at', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="edit"]'));
    expect(disabled(button(el, '[data-action="save"]'))).toBe(true);

    input(el.querySelector('void-textarea[name="description"]'), '');
    input(el.querySelector('select[name="priority"]') as HTMLSelectElement, 'critical');
    input(el.querySelector('[data-field="requirements"] void-textarea'), 'a\nb\nc');
    click(el.querySelector('[data-field="ad_hoc"] [data-action="remove-field"]'));
    click(button(el, '[data-action="save"]'));
    await tick();

    const patch = calls.find((c) => c.method === 'PATCH');
    expect(patch!.body).toEqual({
      description: '',
      priority: 'critical',
      fields_patch: { requirements: ['a', 'b', 'c'], ad_hoc: null },
      expected_updated_at: '2026-01-02T00:00:00Z',
    });
    expect(el.textContent).toContain('Saved');
  });

  it('shows the tags and replaces them on save', async () => {
    const calls = routes(undefined, undefined, { tags: ['docs', 'ga'] });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(Array.from(el.querySelectorAll('[data-testid="summary"] void-tag')).map((t) => t.textContent)).toEqual(['docs', 'ga']);
    click(button(el, '[data-action="edit"]'));
    const box = el.querySelector('void-input[name="tags"]');
    input(box, 'ga docs');
    expect(disabled(button(el, '[data-action="save"]'))).toBe(true); // the same tags
    input(box, 'Security, docs, docs');
    click(button(el, '[data-action="save"]'));
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ tags: ['docs', 'security'], expected_updated_at: '2026-01-02T00:00:00Z' });
  });

  it('assigns a person or agent through the principal picker', async () => {
    resetPrincipalsCache();
    const calls = routes();
    const fetchFn = globalThis.fetch as unknown as { getMockImplementation: () => (u: string, i?: RequestInit) => Promise<Response> };
    const base = fetchFn.getMockImplementation();
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string, init?: RequestInit) =>
        url === '/v1/principals'
          ? Promise.resolve(
              new Response(
                JSON.stringify({
                  available: true,
                  principals: [
                    { kind: 'user', principal: 'sub-1', username: 'ada', display_name: 'Ada', enabled: true },
                    { kind: 'agent', principal: 'agt_1', username: 'bot', display_name: 'Bot', enabled: true },
                  ],
                })
              )
            )
          : base(url, init)
      )
    );
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="edit"]'));
    const picker = el.querySelector('void-combobox[data-assignee-picker]')!;
    expect(Array.from(picker.querySelectorAll('void-option-group-label')).map((l) => l.textContent)).toEqual(['Humans', 'Agents']);
    picker.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'agt_1' } }));
    flush();
    click(button(el, '[data-action="save"]'));
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ assigned_agent_id: 'agt_1', expected_updated_at: '2026-01-02T00:00:00Z' });
    resetPrincipalsCache();
  });

  it('prompts a reload on 409 Conflict', async () => {
    const calls = routes(template, () => ({ status: 409, body: { detail: 'stale write' } }));
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="edit"]'));
    input(el.querySelector('void-input[name="title"]'), 'Renamed');
    click(button(el, '[data-action="save"]'));
    await tick();
    const banner = el.querySelector('[data-testid="conflict"]');
    expect(banner).not.toBeNull();

    click(banner!.querySelector('void-button'));
    await tick();
    expect(el.querySelector('[data-testid="conflict"]')).toBeNull();
    expect(el.querySelector('void-input[name="title"]')!.getAttribute('value')).toBe('Fix bug');
    expect(calls.filter((c) => c.url === '/v1/items/wi_1' && c.method === 'GET').length).toBe(2);
  });

  it('transitions via POST /v1/items/{id}/transition', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-transition="trn_start"]'));
    await tick();
    expect(calls.find((c) => c.url.endsWith('/transition'))!.body).toEqual({ transition_id: 'trn_start' });
    expect(el.querySelector('[data-testid="current-step"]')!.textContent).toBe('Doing');
    expect(button(el, '[data-transition="trn_submit"]')).not.toBeNull();
  });

  it('asks for a reason only once a move that needs one is chosen', async () => {
    const calls = routes({
      ...template,
      transitions: [
        ...template.transitions,
        { id: 'trn_close', template_id: 'tpl_1', key: 'close_todo', name: 'Close Without Publishing', from_step_id: 'stp_todo', to_step_id: 'stp_doing' },
      ],
      integration_hooks: [{ transition_id: 'trn_close', adapter_type: 'flow', action: 'close_without_publishing' }],
    });
    const el = await mount();
    const reason = () => el.querySelector('void-input[data-action="comment"]');
    const confirm = () => button(el, '[data-action="confirm-move"]');
    const helper = () => el.querySelector('[data-testid="move-panel"] > void-field > void-field-helper');
    expect(reason()).toBeNull();
    click(button(el, '[data-transition="trn_close"]'));
    expect(helper()!.textContent).toBe('Closing without publishing needs a reason.');
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
    expect(disabled(confirm())).toBe(true);
    input(reason(), '  ');
    expect(disabled(confirm())).toBe(true);

    // Cancel forgets the move and its text.
    input(reason(), 'Oops');
    click(button(el, '[data-action="cancel-move"]'));
    expect(reason()).toBeNull();
    click(button(el, '[data-transition="trn_close"]'));
    expect(reason()!.getAttribute('value')).toBe('');

    input(reason(), 'Superseded');
    expect(helper()).toBeNull();
    expect(disabled(confirm())).toBe(false);
    click(confirm());
    await tick();
    expect(calls.find((c) => c.url.endsWith('/transition'))!.body).toEqual({ transition_id: 'trn_close', reason: 'Superseded' });
    expect(reason()).toBeNull();
  });

  it('can add a note to a move that needs no reason', async () => {
    const calls = routes();
    const el = await mount();
    click(button(el, '[data-action="add-note"]'));
    input(el.querySelector('void-input[data-action="comment"]'), 'Picking this up');
    click(button(el, '[data-transition="trn_start"]'));
    await tick();
    expect(calls.find((c) => c.url.endsWith('/transition'))!.body).toEqual({ transition_id: 'trn_start', reason: 'Picking this up' });
  });

  it('asks for a comment before rejecting at a gate', async () => {
    const calls = routes(template, undefined, { current_step_id: 'stp_review' });
    const el = await mount();
    click(button(el, '[data-action="reject"]'));
    expect(el.querySelector('[data-testid="approval-fields"]')).toBeNull();
    input(el.querySelector('void-input[data-action="comment"]'), 'Tests fail');
    click(button(el, '[data-action="confirm-move"]'));
    await tick();
    expect(calls.find((c) => c.url.endsWith('/reject'))!.body).toEqual({ comment: 'Tests fail' });
  });
});

const form = (el: Element) => el.querySelector('form[aria-label="Edit work item"]');
const WRITE_ACTIONS =
  'form, select, void-textarea, void-compose-input, [data-transition], ' +
  ['edit', 'plan', 'approve', 'reject', 'add-note', 'guard-unicebox', 'edit-comment', 'delete-comment', 'delete-attachment', 'cancel-schedule']
    .map((a) => `[data-action="${a}"]`)
    .join(', ');

describe('WorkItemDetail read view', () => {
  it('opens as a formatted summary', async () => {
    routes(template, undefined, {
      description: '## Goal\n\n- [x] **ship**\n\n<script>alert(1)</script>',
      fields: {
        requirements: ['first', 'second'],
        empty: '',
        none: null,
        no_items: [],
        blocked: false,
        notes: 'Line one\n\n1. `two`',
        meta: { owner: { team: 'flow' } },
        combine_branch: 'feat/a_b_c',
      },
    });
    const el = await mount();
    expect(form(el)).toBeNull();
    expect(el.querySelector('void-input, void-textarea, select')).toBeNull();
    expect(el.querySelector('h1')!.textContent).toBe('Fix bug');
    const summary = el.querySelector('[data-testid="summary"]')!;
    for (const t of ['Normal', 'Unassigned', 'flow-sdlc', 'Flow Project']) expect(summary.textContent).toContain(t);
    expect(summary.querySelector('time')!.getAttribute('datetime')).toBe('2026-01-02T00:00:00Z');

    const desc = el.querySelector('[data-testid="description"] void-prose')!;
    expect(desc.querySelector('h3')!.textContent).toBe('Goal');
    expect(desc.querySelector('li input')).toBeNull();
    expect(desc.querySelector('li [role="img"]')!.getAttribute('aria-label')).toBe('Done');
    expect(desc.querySelector('script')).toBeNull();
    expect(desc.textContent).toContain('<script>alert(1)</script>');

    const field = (k: string) => el.querySelector(`[data-read-field="${k}"]`);
    // The hinted field comes first, under its label.
    expect(field('requirements')!.querySelector('dt')!.textContent).toBe('Must have');
    expect(Array.from(field('requirements')!.querySelectorAll('li')).map((l) => l.textContent)).toEqual(['first', 'second']);
    for (const k of ['empty', 'none', 'no_items']) expect(field(k)).toBeNull();
    expect(field('blocked')!.querySelector('dd')!.textContent).toBe('No');
    expect(field('notes')!.querySelector('ol code')!.textContent).toBe('two');
    expect(field('meta')!.textContent).not.toContain('{');
    expect(field('meta')!.textContent).toContain('team: flow');
    expect(field('combine_branch')!.querySelector('dd')!.textContent).toBe('feat/a_b_c');
  });

  it('says so when there is no description or field', async () => {
    routes(template, undefined, { description: ' ', fields: {} });
    const el = await mount();
    expect(el.querySelector('[data-testid="no-description"]')!.textContent).toBe('No description yet.');
    expect(el.querySelector('[data-testid="item-fields"]')).toBeNull();
  });

  it('opens as a summary from a list copy too, without actions until access is known', async () => {
    routes(template, undefined, { can_write: false });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" initial={workItem()} onBack={() => {}} />, el);
    flush();
    expect(el.querySelector('[data-testid="summary"]')).not.toBeNull();
    expect(el.querySelector(WRITE_ACTIONS)).toBeNull();
    await tick();
    expect(el.querySelector(WRITE_ACTIONS)).toBeNull();
  });

  it('offers no change without write access', async () => {
    for (const over of [{}, { current_step_id: 'stp_review' }, { bucket: 'icebox' }]) {
      routes(template, undefined, { can_write: false, ...over });
      const el = await mount();
      expect(el.querySelector('[data-testid="summary"]')).not.toBeNull();
      expect(el.querySelector('[data-testid="description"]')!.textContent).toBe('desc');
      expect(el.querySelector('[data-testid="horizon"]')).not.toBeNull();
      expect(el.querySelector(WRITE_ACTIONS)).toBeNull();
    }
  });

  it('lets a caller comment who may not change the item', async () => {
    routes(template, undefined, { can_write: false, can_comment: true });
    const el = await mount();
    expect(el.querySelector('[data-action="edit"]')).toBeNull();
    expect(el.querySelector('[data-transition]')).toBeNull();
    expect(el.querySelector('[data-drawer-section="discussion"]')).not.toBeNull();
  });

  it('keeps write access after a change, whose answer does not repeat it', async () => {
    routes(template, undefined, { can_write: true });
    const el = await mount();
    click(button(el, '[data-transition="trn_start"]'));
    await tick();
    expect(button(el, '[data-action="edit"]')).not.toBeNull();
  });
});

describe('WorkItemDetail editing', () => {
  it('returns to the read view after saving', async () => {
    routes();
    const el = await mount();
    click(button(el, '[data-action="edit"]'));
    expect(form(el)).not.toBeNull();
    expect(el.querySelector('[data-testid="summary"], [data-testid="description"]')).toBeNull();
    input(el.querySelector('void-textarea[name="description"]'), '**new**');
    // Moving now would lose the edit.
    expect(disabled(button(el, '[data-transition="trn_start"]'))).toBe(true);
    click(button(el, '[data-action="save"]'));
    await tick();
    expect(form(el)).toBeNull();
    expect(el.querySelector('[data-testid="description"] strong')!.textContent).toBe('new');
  });

  it('cancels at once without changes, and asks first with changes', async () => {
    const calls = routes();
    const el = await mount();
    const dialog = () => el.querySelector('void-dialog')!;
    click(button(el, '[data-action="edit"]'));
    click(button(el, '[data-action="cancel-edit-item"]'));
    expect(form(el)).toBeNull();

    click(button(el, '[data-action="edit"]'));
    input(el.querySelector('void-input[name="title"]'), 'Renamed');
    click(button(el, '[data-action="cancel-edit-item"]'));
    expect(dialog().hasAttribute('open')).toBe(true);
    click(button(el, '[data-action="keep-editing"]'));
    expect(dialog().hasAttribute('open')).toBe(false);
    expect(el.querySelector('void-input[name="title"]')!.getAttribute('value')).toBe('Renamed');

    click(button(el, '[data-action="cancel-edit-item"]'));
    click(button(el, '[data-action="discard-edits"]'));
    expect(form(el)).toBeNull();
    expect(dialog().hasAttribute('open')).toBe(false);
    click(button(el, '[data-action="edit"]'));
    expect(el.querySelector('void-input[name="title"]')!.getAttribute('value')).toBe('Fix bug');
    expect(calls.some((c) => c.method === 'PATCH')).toBe(false);
  });

  it('asks before dropping field text that does not parse', async () => {
    routes(template, undefined, { fields: { meta: { a: 1 } } });
    const el = await mount();
    click(button(el, '[data-action="edit"]'));
    input(el.querySelector('[data-field="meta"] void-textarea'), '{"a":');
    click(button(el, '[data-action="cancel-edit-item"]'));
    expect(el.querySelector('void-dialog')!.hasAttribute('open')).toBe(true);
  });

  it('holds the shell busy flag only while there are unsaved edits', async () => {
    routes();
    const host = document.createElement('div');
    const tracker = createBusyTracker(host);
    render(() => <BusyContext value={tracker}><WorkItemDetail itemId="wi_1" onBack={() => {}} /></BusyContext>, host);
    await tick();
    click(button(host, '[data-action="edit"]'));
    expect(host.hasAttribute(BUSY_ATTR)).toBe(false);
    input(host.querySelector('void-input[name="title"]'), 'Renamed');
    expect(host.getAttribute(BUSY_ATTR)).toBe('true');
    click(button(host, '[data-action="cancel-edit-item"]'));
    click(button(host, '[data-action="discard-edits"]'));
    expect(host.hasAttribute(BUSY_ATTR)).toBe(false);
  });
});

describe('WorkItemDetail changes made elsewhere', () => {
  const elsewhere = { title: 'Their title', updated_at: '2026-01-09T00:00:00Z' };
  const look = async () => {
    window.dispatchEvent(new Event('focus'));
    await tick();
  };

  it('refreshes the read view without a warning', async () => {
    routes(template, undefined, {}, () => elsewhere);
    const el = await mount();
    expect(el.querySelector('h1')!.textContent).toBe('Fix bug');
    await look();
    expect(el.querySelector('h1')!.textContent).toBe('Their title');
    expect(el.querySelector('[data-testid="conflict"]')).toBeNull();
  });

  it('warns while editing and keeps the edit', async () => {
    routes(template, undefined, {}, () => elsewhere);
    const el = await mount();
    click(button(el, '[data-action="edit"]'));
    input(el.querySelector('void-input[name="title"]'), 'My title');
    await look();
    expect(el.querySelector('[data-testid="conflict"]')).not.toBeNull();
    expect(el.querySelector('void-input[name="title"]')!.getAttribute('value')).toBe('My title');

    // Giving up the edit shows their version.
    click(button(el, '[data-action="cancel-edit-item"]'));
    click(button(el, '[data-action="discard-edits"]'));
    await tick();
    expect(el.querySelector('[data-testid="conflict"]')).toBeNull();
    expect(el.querySelector('h1')!.textContent).toBe('Their title');
  });

  it('keeps a typed reason, but not the chosen move, when the item has moved on', async () => {
    routes(template, undefined, { current_step_id: 'stp_review' }, () => ({ ...elsewhere, current_step_id: 'stp_doing' }));
    const el = await mount();
    click(button(el, '[data-action="reject"]'));
    input(el.querySelector('void-input[data-action="comment"]'), 'Tests fail');
    await look();
    expect(button(el, '[data-action="confirm-move"]')).toBeNull();
    expect(button(el, '[data-transition="trn_submit"]')).not.toBeNull();
    expect(el.querySelector('void-input[data-action="comment"]')!.getAttribute('value')).toBe('Tests fail');
  });
});

describe('WorkItemDetail Combine links', () => {
  const sha = '0123456789abcdef0123456789abcdef01234567';
  const item = {
    approved_commit: sha,
    fields: {
      combine_repo: 'org/flow',
      combine_branch: 'feat/a/b',
      base_branch: 'master',
      combine_pr_number: 12,
      github_pr_number: '57',
      github_pr_url: 'https://github.com/Work-Fort/Flow/pull/57',
      published_commit: sha,
    },
  };

  it('renders Combine routes that dispatch workfort:open-route, plus the external GitHub PR', async () => {
    const warn = vi.spyOn(console, 'warn');
    const error = vi.spyOn(console, 'error');
    routes(template, undefined, item);
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();

    const seen: unknown[] = [];
    const h = (e: Event) => seen.push((e as CustomEvent).detail);
    window.addEventListener('workfort:open-route', h);
    expect(button(el, '[data-combine-link="pull"]')!.textContent).toContain('Assets PR #');
    for (const kind of ['compare', 'pull', 'upstream_pull', 'commit']) click(button(el, `[data-combine-link="${kind}"]`));
    window.removeEventListener('workfort:open-route', h);
    expect(seen).toEqual([
      '/combine/repos/org/flow/compare?base=master&head=feat%2Fa%2Fb',
      '/combine/repos/org/flow/pulls/12',
      '/combine/repos/org/flow/upstream/pulls/57',
      `/combine/repos/org/flow/commits/${sha}`,
    ]);
    expect(button(el, '[data-combine-link="commit"]')!.textContent).toContain('Approved / Published 0123456');
    expect(el.querySelector('a[href^="/combine"]')).toBeNull();

    const gh = el.querySelector('a[data-external-link="github_pr"]')!;
    expect(gh.getAttribute('href')).toBe('https://github.com/Work-Fort/Flow/pull/57');
    expect(gh.getAttribute('target')).toBe('_blank');
    expect(gh.getAttribute('rel')).toBe('noopener noreferrer');

    const strict = [...warn.mock.calls, ...error.mock.calls].flat().filter((a) => String(a).includes('STRICT_READ_UNTRACKED'));
    expect(strict).toEqual([]);
    warn.mockRestore();
    error.mockRestore();
  });

  it('hides the section when no Combine repo or GitHub URL is known', async () => {
    routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[aria-label="Code and reviews"]')).toBeNull();
  });
});

describe('WorkItemDetail: blocking', () => {
  const asks = {
    ...template,
    steps: [
      { id: 'stp_todo', template_id: 'tpl_1', key: 'open', name: 'Open', type: 'task', position: 0 },
      { id: 'stp_ha_blocked', template_id: 'tpl_1', key: 'blocked', name: 'Blocked', type: 'task', position: 1 },
      { id: 'stp_done', template_id: 'tpl_1', key: 'done', name: 'Done', type: 'task', position: 2 },
    ],
    transitions: [
      { id: 'trn_block', template_id: 'tpl_1', key: 'block', name: 'Block', from_step_id: 'stp_todo', to_step_id: 'stp_ha_blocked' },
      { id: 'trn_complete', template_id: 'tpl_1', key: 'complete', name: 'Complete', from_step_id: 'stp_todo', to_step_id: 'stp_done' },
    ],
    integration_hooks: [{ id: 'h', transition_id: 'trn_block', action: 'require_reason' }],
  };

  it('offers Complete first, and asks what the item waits for before it blocks it', async () => {
    const calls = routes(asks, undefined, { current_step_id: 'stp_todo' });
    const el = await mount();
    expect(el.querySelector('[data-testid="head-actions"] void-button[variant="filled"]')!.getAttribute('data-transition')).toBe('trn_complete');
    const entry = el.querySelector('void-dropdown-menu-item[data-transition="trn_block"]')!;
    expect(entry.textContent!.trim()).toBe('Block…');
    entry.dispatchEvent(new CustomEvent('void-select'));
    await tick();
    const dialog = el.querySelector('[data-block-dialog]')!;
    expect(dialog.hasAttribute('open')).toBe(true);
    expect(disabled(dialog.querySelector('[data-action="confirm-block"]'))).toBe(true);
    input(dialog.querySelector('void-input'), 'The webhook URL');
    await tick();
    click(dialog.querySelector('[data-action="confirm-block"]'));
    await tick();
    expect(calls.filter((c) => c.url.endsWith('/transition')).map((c) => c.body)).toEqual([{ transition_id: 'trn_block', reason: 'The webhook URL' }]);
    expect(dialog.hasAttribute('open')).toBe(false);
  });
});
