// SPDX-License-Identifier: Apache-2.0
// Mounts and uses the two components that remember choices of the user, and
// checks that the guard of no-browser-storage.setup.ts works.
import { render } from '@solidjs/web';
import { beforeEach, describe, expect, it } from 'vitest';
import { QuickView } from '../../src/components/quick-view';
import { Workspace } from '../../src/components/workspace';
import { resetUIPreferences } from '../../src/stores/preferences';
import { choose, click, input, instance, mockFetch, planningMilestones, template, tick, workItem } from '../helpers';
import { takeStorageAccesses } from '../no-browser-storage.setup';

describe('browser storage at run time', () => {
  beforeEach(resetUIPreferences);

  const prefs = '/v1/me/preferences';
  const api = () =>
    mockFetch((c) => {
      const path = c.url.split('?')[0];
      if (path === prefs) return { body: { preferences: (c.body as { preferences?: object } | undefined)?.preferences ?? {} } };
      if (path === '/v1/instances') return { body: [instance] };
      if (path === '/v1/instances/ins_1') return { body: instance };
      if (path === '/v1/templates/tpl_1') return { body: template };
      if (path === '/v1/instances/ins_1/items') return { body: [workItem()] };
      if (path === '/v1/items/wi_1') return { body: workItem() };
      if (path === '/v1/milestones') {
        const scope = new URLSearchParams(c.url.split('?')[1]).get('scope_type');
        return { body: planningMilestones.filter((m) => m.scope_type === scope) };
      }
      return { body: [] };
    });
  const saved = (calls: ReturnType<typeof api>) => calls.filter((c) => c.url === prefs && c.method === 'PATCH').map((c) => c.body);

  it('would be noticed, also when the code catches the error', () => {
    for (const use of [
      () => localStorage.getItem('k'),
      () => window.sessionStorage.setItem('k', 'v'),
      () => ({ ...localStorage }),
      () => indexedDB,
      () => caches,
      () => document.cookie,
      () => (document.cookie = 'k=v'),
    ]) {
      expect(use).toThrow('banned');
    }
    expect(takeStorageAccesses()).toEqual(['localStorage', 'sessionStorage', 'localStorage', 'indexedDB', 'caches', 'cookie', 'cookie']);
  });

  it('is not used by Workspace', async () => {
    const calls = api();
    const el = document.createElement('div');
    const dispose = render(() => <Workspace instanceId="ins_1" onOpenItem={() => {}} />, el);
    await tick();
    input(el.querySelector('select[data-filter="milestone"]'), 'all');
    choose(el.querySelector('void-segmented-control[aria-label="View"]'), 'list');
    await tick();
    expect(saved(calls)).toEqual([{ preferences: { workspace_scopes: { ins_1: 'all' } } }, { preferences: { workspace_views: { ins_1: 'list' } } }]);
    dispose();
    expect(takeStorageAccesses()).toEqual([]);
  });

  it('is not used by QuickView', async () => {
    const calls = api();
    const el = document.createElement('div');
    const dispose = render(
      () => <QuickView itemId="wi_1" directory={undefined} detailHref={(id) => id} onOpenDetail={() => {}} onClose={() => {}} onChanged={() => {}} />,
      el
    );
    await tick();
    click(el.querySelector('[data-action="toggle-discussion"]'));
    await tick();
    expect(saved(calls)).toEqual([{ preferences: { quick_view_discussion_hidden: true } }]);
    dispose();
    expect(takeStorageAccesses()).toEqual([]);
  });
});
