// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { flush } from 'solid-js';
import { WorkItemDetail } from '../../src/components/work-item-detail';
import { resetPrincipalsCache } from '../../src/stores/principals';
import { click, input, instance, mockFetch, template, tick, workItem } from '../helpers';

function routes(
  tmpl: unknown = template,
  patch?: (body: Record<string, unknown>) => { status?: number; body?: unknown },
  item: Record<string, unknown> = {}
) {
  let current = workItem(item);
  return mockFetch((c) => {
    if (c.url === '/v1/items/wi_1' && c.method === 'GET') return { body: current };
    if (c.url === '/v1/items/wi_1' && c.method === 'PATCH') {
      const res = patch?.(c.body as Record<string, unknown>);
      if (res) return res;
      current = { ...current, ...(c.body as object), updated_at: '2026-01-03T00:00:00Z' };
      return { body: current };
    }
    if (c.url === '/v1/instances/ins_1') return { body: { ...instance, ui_config: { field_hints: { requirements: 'string_list' } } } };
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

const button = (el: Element, sel: string) => el.querySelector(`void-button${sel}`);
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
    expect(button(el, '[data-transition="trn_start"]')!.textContent).toContain('Doing');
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
    expect(link.textContent).toBe('flow-sdlc board');
    expect(link.getAttribute('href')).toBe('/forts/main/flow/b/ins_1');
    click(link);
    expect(opened).toEqual(['ins_1']);
  });

  it('saves only changed core fields plus a fields_patch with expected_updated_at', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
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

  it('needs a reason to close without publishing', async () => {
    const calls = routes({
      ...template,
      transitions: [
        ...template.transitions,
        { id: 'trn_close', template_id: 'tpl_1', key: 'close_todo', name: 'Close Without Publishing', from_step_id: 'stp_todo', to_step_id: 'stp_doing' },
      ],
      integration_hooks: [{ transition_id: 'trn_close', adapter_type: 'flow', action: 'close_without_publishing' }],
    });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    const close = () => button(el, '[data-transition="trn_close"]');
    const reason = el.querySelector('void-input[data-action="comment"]');
    expect(disabled(close())).toBe(true);
    expect(disabled(button(el, '[data-transition="trn_start"]'))).toBe(false);
    input(reason, '  ');
    expect(disabled(close())).toBe(true);
    input(reason, 'Superseded');
    expect(disabled(close())).toBe(false);
    click(close());
    await tick();
    expect(calls.find((c) => c.url.endsWith('/transition'))!.body).toEqual({ transition_id: 'trn_close', reason: 'Superseded' });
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
