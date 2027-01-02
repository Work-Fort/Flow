// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { mount, unmount } from '../../src/index';
import { windowLabel, windowOptions } from '../../src/lib/badge-window';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const PREFS = '/v1/me/preferences';
const SUMMARY = '/v1/me/action-summary';

const prefs = (within?: string) => ({ body: { preferences: within === undefined ? {} : { badge_due_within: within } } });
const failure = { status: 500, body: { detail: 'boom' } };

describe('windowOptions', () => {
  it('offers the presets, and a stored window that is not one of them', () => {
    expect(windowOptions(null)).toEqual([
      { value: '86400', label: '24 hours' },
      { value: '259200', label: '3 days' },
      { value: '604800', label: 'Week' },
      { value: '2592000', label: 'Month' },
      { value: 'any', label: 'All' },
    ]);
    expect(windowOptions(86400)).toHaveLength(5);
    expect(windowOptions(432000).map((o) => o.label)).toEqual(['24 hours', '3 days', '5 days', 'Week', 'Month', 'All']);
    expect(windowOptions(0)[0]).toEqual({ value: '0', label: 'Only overdue' });
  });

  it('names a window in its largest whole unit', () => {
    expect([0, 1, 45, 60, 5400, 7200, 172800].map(windowLabel)).toEqual([
      'Only overdue', '1 second', '45 seconds', '1 minute', '90 minutes', '2 hours', '2 days',
    ]);
  });
});

describe('/flow/settings', () => {
  let el: HTMLElement | undefined;

  /** Opens the deep link on a Flow that stores what it is sent; `onPrefs` may answer instead. */
  async function open(stored?: string, onPrefs?: (c: Call) => ReturnType<typeof prefs> | typeof failure | undefined) {
    const calls = mockFetch((c) => {
      if (c.url === SUMMARY) return { body: { assigned_count: 7, approval_count: 0, total_count: 7, ...(stored && { due_soon_count: stored === '0s' ? 0 : 2 }) } };
      if (c.url === '/v1/settings/nexus-origins') return { status: 403, body: { code: 'permission_denied' } };
      if (c.url === '/v1/settings/runtime') return { status: 403, body: { detail: 'forbidden' } };
      if (c.url !== PREFS) return { body: [] };
      const special = onPrefs?.(c);
      if (special) return special;
      if (c.method === 'PATCH') {
        const body = c.body as { clear_badge_due_within?: boolean; preferences?: { badge_due_within: string } };
        stored = body.clear_badge_due_within ? undefined : body.preferences!.badge_due_within;
      }
      return prefs(stored);
    });
    el = document.createElement('div');
    mount(el, { connected: true, route: '/flow/settings' });
    await settle();
    return calls;
  }

  const settle = async () => {
    await tick();
    flush();
  };
  const select = () => el!.querySelector<HTMLSelectElement>('select[aria-label="Show items that are due within"]');
  const choose = async (value: string) => {
    input(select(), value);
    await settle();
  };
  const selectedLabel = () => select()!.selectedOptions[0]!.textContent;
  const retry = () => Array.from(el!.querySelectorAll('void-button')).find((b) => b.textContent === 'Try again');
  const patches = (calls: Call[]) => calls.filter((c) => c.method === 'PATCH').map((c) => c.body);
  const summaries = (calls: Call[]) => calls.filter((c) => c.url === SUMMARY).length;
  const badge = () => el!.querySelector('[data-count="nav"]')?.textContent;

  afterEach(() => {
    if (el) unmount(el);
    el = undefined;
    vi.unstubAllGlobals();
  });

  it('shows the stored window under its headings', async () => {
    await open('86400s');
    expect(el!.querySelector('a[data-nav="settings"]')!.getAttribute('aria-current')).toBe('page');
    expect(el!.querySelector('h1')!.textContent).toBe('Settings');
    expect(el!.querySelector('h2')!.textContent).toBe('Action Queue');
    expect(el!.textContent).toContain('Overdue items and items without a due date always show. You can look further ahead at any time.');
    expect(select()!.value).toBe('86400');
    expect(select()!.closest('void-card')).not.toBeNull();
    expect(el!.textContent).not.toContain('Saved');
    expect(retry()).toBeUndefined();
  });

  it('saves a preset and refreshes the badge', async () => {
    const calls = await open();
    expect(selectedLabel()).toBe('All');
    expect(badge()).toBe('7');
    const before = summaries(calls);
    await choose('86400');
    expect(patches(calls)).toEqual([{ preferences: { badge_due_within: '86400s' } }]);
    expect(selectedLabel()).toBe('24 hours');
    expect(el!.querySelector('[role="status"]')!.textContent).toBe('Saved');
    expect(summaries(calls)).toBe(before + 1);
    expect(badge()).toBe('2');
  });

  it('clears the window with All', async () => {
    const calls = await open('3600s');
    expect(badge()).toBe('2');
    await choose('any');
    expect(patches(calls)).toEqual([{ clear_badge_due_within: true }]);
    expect(selectedLabel()).toBe('All');
    expect(badge()).toBe('7');
  });

  it('hides the badge when no item is within the window', async () => {
    await open('0s');
    expect(badge()).toBeUndefined();
  });

  it.each([
    ['0s', 'Only overdue'],
    ['5400s', '90 minutes'],
    ['172800s', '2 days'],
  ])('offers a stored window of %s as "%s"', async (stored, label) => {
    await open(stored);
    expect(select()!.options).toHaveLength(6);
    expect(selectedLabel()).toBe(label);
  });

  it('saves one choice at a time and ends on the last', async () => {
    const calls = await open();
    input(select(), '86400');
    input(select(), '259200');
    input(select(), '604800');
    expect(patches(calls)).toHaveLength(1);
    await settle();
    expect(patches(calls)).toEqual([
      { preferences: { badge_due_within: '86400s' } },
      { preferences: { badge_due_within: '604800s' } },
    ]);
    expect(selectedLabel()).toBe('Week');
  });

  it('offers another try when loading fails', async () => {
    let fail = true;
    await open('3600s', () => (fail ? failure : undefined));
    expect(el!.textContent).toContain('Could not load this setting.');
    expect(select()).toBeNull();
    fail = false;
    click(retry());
    await settle();
    expect(selectedLabel()).toBe('1 hour');
    expect(el!.textContent).not.toContain('Could not load this setting.');
    expect(retry()).toBeUndefined();
  });

  it('goes back to the stored window when saving fails, and saves the choice on another try', async () => {
    let fail = true;
    const calls = await open('3600s', (c) => (fail && c.method === 'PATCH' ? failure : undefined));
    const before = summaries(calls);
    await choose('604800');
    expect(el!.querySelector('[role="alert"]')!.textContent).toBe('Could not save this setting.');
    expect(selectedLabel()).toBe('1 hour');
    expect(summaries(calls)).toBe(before);
    fail = false;
    click(retry());
    await settle();
    expect(patches(calls)).toHaveLength(2);
    expect(selectedLabel()).toBe('Week');
    expect(el!.textContent).toContain('Saved');
    expect(el!.textContent).not.toContain('Could not save this setting.');
    expect(summaries(calls)).toBe(before + 1);
  });
});
