// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { createSignal } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { BoardsView } from '../../src/components/boards-view';
import { board, click, input, mockFetch, tick } from '../helpers';

const boards = [
  board({ instance_id: 'ins_u', name: 'Loose', project_id: undefined, project_name: undefined, total: 0, done: 0, in_progress: 0, excluded: 0, steps: [] }),
  board({ instance_id: 'ins_a', name: 'app-sdlc', project_id: 'prj_a', project_name: 'app', excluded: 0 }),
  board(),
  board({ instance_id: 'ins_ops', name: 'infrastructure-ops' }),
];

let dispose: (() => void) | undefined;
afterEach(() => {
  dispose?.();
  vi.unstubAllGlobals();
});

async function mount(body: unknown, status = 200) {
  const calls = mockFetch((c) => (c.url === '/v1/boards' ? { status, body } : undefined));
  const opened: string[] = [];
  const el = document.createElement('div');
  dispose = render(() => {
    const [q, setQ] = createSignal('');
    return <BoardsView query={q()} onQueryChange={setQ} boardHref={(id) => `/flow/b/${id}`} onOpenBoard={(id) => opened.push(id)} />;
  }, el);
  await tick();
  return { el, calls, opened };
}

const rows = (el: Element) => Array.from(el.querySelectorAll('tr[data-row]')).map((r) => r.getAttribute('data-row'));

describe('BoardsView', () => {
  it('groups boards by project with one request, boards without a project last', async () => {
    const { el, calls } = await mount(boards);
    expect(Array.from(el.querySelectorAll('h2')).map((h) => h.textContent)).toEqual(['app', 'Infrastructure', 'No project']);
    expect(rows(el)).toEqual(['ins_a', 'ins_mig', 'ins_ops', 'ins_u']);
    expect(calls.map((c) => c.url)).toEqual(['/v1/boards']);
  });

  it('shows progress, counts per step and the last update', async () => {
    const { el } = await mount(boards);
    const row = el.querySelector('tr[data-row="ins_mig"]')!;
    expect(row.querySelector('void-progress')!.getAttribute('value')).toBe('40');
    expect(row.querySelector('[data-progress]')!.textContent).toBe('2/5 done · 1 in progress · 1 declined or superseded');
    expect(Array.from(row.querySelectorAll('[data-step]')).map((s) => s.textContent)).toEqual([
      'Queued 2',
      'In Progress 1',
      'Done 2',
      'Declined or Superseded 1',
    ]);
    expect(row.querySelector('time')!.getAttribute('datetime')).toBe('2026-01-05T00:00:00Z');
    expect(el.querySelector('tr[data-row="ins_u"]')!.textContent).toContain('No items');
  });

  it('searches by name and opens a board', async () => {
    const { el, opened } = await mount(boards);
    input(el.querySelector('void-input[type="search"]'), 'MIGR');
    expect(rows(el)).toEqual(['ins_mig']);
    const link = el.querySelector('[data-action="open-item"]')!;
    expect(link.getAttribute('href')).toBe('/flow/b/ins_mig');
    click(link);
    expect(opened).toEqual(['ins_mig']);
    input(el.querySelector('void-input[type="search"]'), 'zzz');
    expect(el.textContent).toContain('No matching boards');
  });

  it('reports an empty list and a failed request', async () => {
    const empty = await mount([]);
    expect(empty.el.textContent).toContain('No boards');
    dispose!();
    const failed = await mount({}, 500);
    expect(failed.el.textContent).toContain('Failed to load boards');
  });
});
