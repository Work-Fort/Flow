// SPDX-License-Identifier: Apache-2.0
import { flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { resetUIPreferences, useUIPreferences } from '../src/stores/preferences';
import { tick } from './helpers';

interface Request {
  method: string;
  body?: { preferences: Record<string, unknown> };
  answer: (preferences: object, status?: number) => Promise<void>;
}

let requests: Request[];

/** Every request waits until the test answers it. */
beforeEach(() => {
  resetUIPreferences();
  requests = [];
  vi.stubGlobal('fetch', (_url: string, init: RequestInit) =>
    new Promise((resolve) => {
      requests.push({
        method: init.method!,
        body: init.body ? JSON.parse(init.body as string) : undefined,
        answer: async (preferences, status = 200) => {
          resolve(new Response(JSON.stringify({ preferences }), { status }));
          await tick(0);
          flush();
        },
      });
    })
  );
});

afterEach(() => vi.unstubAllGlobals());

describe('UI preferences', () => {
  it('shows what Flow stores once it answered', async () => {
    const p = useUIPreferences();
    expect([p.ready(), p.discussionHidden(), p.view('ins_1'), p.scope('ins_1')]).toEqual([false, false, null, 'active']);
    await requests[0].answer({ quick_view_discussion_hidden: true, workspace_views: { ins_1: 'list' }, workspace_scopes: { ins_1: 'all' } });
    expect([p.ready(), p.discussionHidden(), p.view('ins_1'), p.scope('ins_1'), p.view('ins_2')]).toEqual([true, true, 'list', 'all', null]);
  });

  it('is ready with the defaults when Flow cannot be read', async () => {
    const p = useUIPreferences();
    await requests[0].answer({}, 500);
    expect([p.ready(), p.discussionHidden(), p.view('ins_1')]).toEqual([true, false, null]);
  });

  it('reads again for each component, and picks up a choice made elsewhere', async () => {
    const p = useUIPreferences();
    await requests[0].answer({ workspace_views: { ins_1: 'list' } });
    expect(useUIPreferences()).toBe(p);
    expect([p.ready(), p.view('ins_1')]).toEqual([true, 'list']);
    await requests[1].answer({ workspace_views: { ins_1: 'kanban' } });
    expect(p.view('ins_1')).toBe('kanban');
  });

  it('shows a choice at once, and saves one at a time', async () => {
    const p = useUIPreferences();
    p.setView('ins_1', 'list');
    flush();
    expect(p.view('ins_1')).toBe('list');
    p.setView('ins_1', 'kanban');
    p.setScope('ins_1', 'all');
    p.setDiscussionHidden(true);
    flush();
    expect(requests.map((r) => r.method)).toEqual(['GET', 'PATCH']);
    await requests[1].answer({ workspace_views: { ins_1: 'list' } });
    // The answer to the first save does not undo the later choices.
    expect([p.view('ins_1'), p.scope('ins_1'), p.discussionHidden()]).toEqual(['kanban', 'all', true]);
    expect(requests.slice(2).map((r) => r.body)).toEqual([
      { preferences: { quick_view_discussion_hidden: true, workspace_views: { ins_1: 'kanban' }, workspace_scopes: { ins_1: 'all' } } },
    ]);
    await requests[2].answer(requests[2].body!.preferences);
    // Nor does the older read, which comes last.
    await requests[0].answer({});
    expect([p.ready(), p.view('ins_1'), p.scope('ins_1'), p.discussionHidden()]).toEqual([true, 'kanban', 'all', true]);
    expect(requests).toHaveLength(3);
  });

  it('keeps a choice Flow refused on the page, without sending it again', async () => {
    const p = useUIPreferences();
    await requests[0].answer({});
    p.setView('ins_1', 'list');
    await requests[1].answer({}, 422);
    expect(p.view('ins_1')).toBe('list');
    p.setDiscussionHidden(true);
    expect(requests[2].body).toEqual({ preferences: { quick_view_discussion_hidden: true } });
    await requests[2].answer({ quick_view_discussion_hidden: true });
    expect([p.view('ins_1'), p.discussionHidden()]).toEqual(['list', true]);
    // Once saved, it follows Flow again.
    p.setView('ins_1', 'list');
    await requests[3].answer({ workspace_views: { ins_1: 'list' } });
    useUIPreferences();
    await requests[4].answer({ workspace_views: { ins_1: 'kanban' } });
    expect(p.view('ins_1')).toBe('kanban');
  });
});
