// SPDX-License-Identifier: Apache-2.0
import { describe, it, expect, afterEach, vi } from 'vitest';
import { mount, unmount, manifest } from '../src/index';
import { getAPIBase, setAPIBase } from '../src/client';

describe('flow remote contract', () => {
  afterEach(() => {
    setAPIBase('');
    vi.unstubAllGlobals();
  });

  it('exports the ServiceModule manifest', () => {
    expect(manifest.name).toBe('flow');
    expect(manifest.label).toBe('Workflows');
    expect(manifest.route).toBe('/flow');
  });

  it('mounts with apiBase and cold-start route, reacts to deep-link events, and unmounts cleanly', async () => {
    const fetchMock = vi.fn().mockImplementation((url: string) => {
      if (url.includes('/v1/agents')) {
        return Promise.resolve(new Response(JSON.stringify({ agents: [] }), { status: 200 }));
      }
      if (url.includes('/v1/audit')) {
        return Promise.resolve(new Response(JSON.stringify({ events: [], total: 0 }), { status: 200 }));
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal('fetch', fetchMock);

    const el = document.createElement('div');
    mount(el, {
      fort: 'main',
      apiBase: '/forts/main/api/flow/',
      connected: true,
      route: '/flow/agents',
    });

    expect(getAPIBase()).toBe('/forts/main/api/flow');
    expect(el.children.length).toBeGreaterThan(0);
    expect(el.textContent).toContain('Agent Pool');
    await new Promise(r => setTimeout(r, 10));
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/forts/main/api/flow/v1/agents'),
      expect.objectContaining({ credentials: 'same-origin' }),
    );

    window.dispatchEvent(
      new CustomEvent('workfort:deep-link', {
        detail: { serviceRoute: '/flow', path: '/flow/audit' },
      }),
    );
    await new Promise(r => setTimeout(r, 10));
    expect(el.textContent).toContain('Audit Log');
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/forts/main/api/flow/v1/audit'),
      expect.objectContaining({ credentials: 'same-origin' }),
    );

    unmount(el);
    expect(el.children.length).toBe(0);
  });
});
