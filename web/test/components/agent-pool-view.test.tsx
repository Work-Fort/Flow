// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { AgentPoolView } from '../../src/components/agent-pool-view';
import { mockFetch, tick } from '../helpers';

let dispose: (() => void) | undefined;

afterEach(() => {
  dispose?.();
  dispose = undefined;
  vi.unstubAllGlobals();
});

describe('AgentPoolView', () => {
  it('shows Claimed and Idle as a dot and a word, not as badges', async () => {
    mockFetch((c) =>
      c.url === '/v1/agents'
        ? {
            body: {
              agents: [
                { id: 'agt_1', name: 'dev-1', current_project: 'flow', current_role: 'developer', lease_expires_at: '2099-01-01T00:00:00Z' },
                { id: 'agt_2', name: 'dev-2', model: 'model-b' },
              ],
            },
          }
        : undefined
    );
    const el = document.createElement('div');
    dispose = render(() => <AgentPoolView />, el);
    await tick();
    const states = Array.from(el.querySelectorAll('void-row void-state'));
    expect(states.map((s) => [s.textContent, s.getAttribute('color')])).toEqual([
      ['Claimed', 'success'],
      ['Idle', 'default'],
    ]);
    expect(el.querySelectorAll('void-badge')).toHaveLength(0);
    const stack = el.querySelector('void-toolbar')!.parentElement!;
    expect([stack.tagName, stack.getAttribute('gap')]).toEqual(['VOID-STACK', 'stack']);
  });
});
