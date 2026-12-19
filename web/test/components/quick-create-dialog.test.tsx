// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { flush } from 'solid-js';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { QuickCreateDialog } from '../../src/components/quick-create-dialog';
import { resetPrincipalsCache } from '../../src/stores/principals';
import type { CreateWorkItemBody } from '../../src/stores/work-items';
import { click, input, mockFetch, tick } from '../helpers';

afterEach(() => {
  vi.unstubAllGlobals();
  resetPrincipalsCache();
});

async function open(directory: { principals: unknown[]; available: boolean }) {
  mockFetch((c) => (c.url === '/v1/principals' ? { body: directory } : undefined));
  const bodies: CreateWorkItemBody[] = [];
  const el = document.createElement('div');
  render(() => <QuickCreateDialog open onSubmit={async (b) => void bodies.push(b)} onClose={() => {}} />, el);
  await tick();
  input(el.querySelector('void-input[name="title"]'), 'Check the logs');
  return { el, bodies };
}

describe('QuickCreateDialog assignee', () => {
  it('assigns a principal picked from Humans / Agents', async () => {
    const { el, bodies } = await open({
      available: true,
      principals: [{ kind: 'user', principal: 'sub-1', username: 'ada', display_name: 'Ada', enabled: true }],
    });
    const picker = el.querySelector('void-combobox[data-assignee-picker]')!;
    expect(picker.querySelector('void-option-group[data-group="humans"] void-option')!.getAttribute('value')).toBe('sub-1');
    expect(picker.querySelector('void-option-group[data-group="agents"]')).toBeNull();
    picker.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'sub-1' } }));
    flush();
    click(el.querySelector('void-button[data-action="create-item"]'));
    await tick();
    expect(bodies[0]).toMatchObject({ title: 'Check the logs', assigned_agent_id: 'sub-1' });
  });

  it('takes free text without a directory and omits an empty assignee', async () => {
    const { el, bodies } = await open({ principals: [], available: false });
    expect(el.querySelector('void-combobox')).toBeNull();
    click(el.querySelector('void-button[data-action="create-item"]'));
    await tick();
    expect(bodies[0].assigned_agent_id).toBeUndefined();

    input(el.querySelector('void-input[name="title"]'), 'Second');
    input(el.querySelector('void-input[data-assignee-fallback]'), 'flow-dev');
    click(el.querySelector('void-button[data-action="create-item"]'));
    await tick();
    expect(bodies[1].assigned_agent_id).toBe('flow-dev');
  });
});
