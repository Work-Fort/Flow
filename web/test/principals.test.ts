// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it } from 'vitest';
import { assigneeLabel, findPrincipal, groupPrincipals, loadPrincipals, principalName, resetPrincipalsCache } from '../src/stores/principals';
import { mockFetch } from './helpers';

const list = [
  { kind: 'agent', principal: 'agt_b', username: 'zeta-bot', display_name: 'Zeta Bot', enabled: true },
  { kind: 'user', principal: 'sub-2', username: 'bob', display_name: 'Bob', enabled: true },
  { kind: 'USER', principal: 'sub-1', username: 'ada', display_name: 'Ada', enabled: true },
  { kind: 'agent', principal: 'agt_a', username: 'alpha', display_name: '', enabled: true },
  { kind: 'user', principal: 'sub-3', username: 'gone', display_name: 'Gone', enabled: false },
];

afterEach(() => resetPrincipalsCache());

describe('groupPrincipals', () => {
  it('splits Humans from Agents by kind, sorted by name, skipping disabled', () => {
    const g = groupPrincipals(list);
    expect(g.humans.map((p) => p.principal)).toEqual(['sub-1', 'sub-2']);
    expect(g.agents.map((p) => p.principal)).toEqual(['agt_a', 'agt_b']);
  });

  it('is empty without a directory', () => {
    expect(groupPrincipals(undefined)).toEqual({ humans: [], agents: [] });
  });
});

describe('names', () => {
  it('prefers display name, then @username, then the principal', () => {
    expect(principalName(list[0])).toBe('Zeta Bot');
    expect(principalName(list[3])).toBe('@alpha');
    expect(principalName({ kind: 'agent', principal: 'agt_x', username: '', display_name: '' })).toBe('agt_x');
  });

  it('resolves an assignee by principal or username', () => {
    expect(findPrincipal(list, 'sub-2')?.username).toBe('bob');
    expect(findPrincipal(list, '@ada')?.principal).toBe('sub-1');
    expect(assigneeLabel(list, 'alpha')).toBe('@alpha');
    expect(assigneeLabel(list, 'stranger')).toBe('stranger');
    expect(assigneeLabel(list, '')).toBe('Unassigned');
  });
});

describe('loadPrincipals', () => {
  it('loads once and shares the result', async () => {
    const calls = mockFetch(() => ({ body: { principals: list, available: true } }));
    const [a, b] = await Promise.all([loadPrincipals(), loadPrincipals()]);
    expect(a).toBe(b);
    expect(a.available).toBe(true);
    expect(calls.filter((c) => c.url === '/v1/principals')).toHaveLength(1);
  });

  it('degrades to an unavailable directory on error, and retries later', async () => {
    let fail = true;
    const calls = mockFetch(() => (fail ? { status: 502, body: {} } : { body: { principals: list, available: true } }));
    expect(await loadPrincipals()).toEqual({ principals: [], available: false });
    fail = false;
    expect((await loadPrincipals()).available).toBe(true);
    expect(calls).toHaveLength(2);
  });

  it('passes available: false through', async () => {
    mockFetch(() => ({ body: { principals: [], available: false } }));
    expect(await loadPrincipals()).toEqual({ principals: [], available: false });
  });
});
