// SPDX-License-Identifier: Apache-2.0
import { afterEach, describe, expect, it, vi } from 'vitest';
import { buildCombineLinks, normalizeRepo, openCombineRoute, positiveInt, resolveCombineRepo } from '../src/lib/combine-links';

const routes = (fields: Record<string, unknown>, extra: Record<string, unknown> = {}, instance?: unknown) =>
  buildCombineLinks({ fields, ...extra }, instance as never).routes;

describe('normalizeRepo', () => {
  it('trims slashes and .git, keeps raw segments', () => {
    expect(normalizeRepo('flow')).toBe('flow');
    expect(normalizeRepo(' /org/repo.git/ ')).toBe('org/repo');
    expect(normalizeRepo('org/repo/')).toBe('org/repo');
  });
  it('rejects empty and dot segments', () => {
    for (const bad of ['', '/', '.git', 'a//b', 'a/./b', '../x', 'a/..', '.', 42, null]) {
      expect(normalizeRepo(bad)).toBeNull();
    }
  });
});

describe('positiveInt', () => {
  it('accepts numbers and numeric strings', () => {
    expect(positiveInt(12)).toBe(12);
    expect(positiveInt(' 7 ')).toBe(7);
    for (const bad of [0, -1, 1.5, '1.5', 'x', '', null, undefined, '-3']) expect(positiveInt(bad)).toBeNull();
  });
});

describe('resolveCombineRepo', () => {
  it('prefers the combine_repo field', () => {
    const inst = { integration_configs: [{ adapter_type: 'combine', config: { repo: 'other' } }] };
    expect(resolveCombineRepo({ fields: { combine_repo: 'flow' } }, inst)).toBe('flow');
  });
  it('falls back to the instance combine config (object or JSON string)', () => {
    expect(resolveCombineRepo({ fields: {} }, { integration_configs: [{ adapter_type: 'sharkfin', config: { repo: 'nope' } }, { adapter_type: 'combine', config: { repo: 'org/flow' } }] })).toBe('org/flow');
    expect(resolveCombineRepo({ fields: { combine_repo: '  ' } }, { integration_configs: [{ adapter_type: 'combine', config: '{"repo":"flow.git"}' }] })).toBe('flow');
    expect(resolveCombineRepo({ fields: {} }, { integration_configs: [{ adapter_type: 'combine', config: 'not json' }] })).toBeNull();
  });
  it('returns null without a repo', () => {
    expect(resolveCombineRepo({ fields: null }, null)).toBeNull();
  });
});

describe('buildCombineLinks', () => {
  it('returns no routes when no repo resolves', () => {
    expect(routes({ combine_branch: 'feat/x', combine_pr_number: 3 })).toEqual([]);
  });

  it('builds a compare route with base, stripping refs/heads/ and encoding slashed branches', () => {
    const r = routes({ combine_repo: 'org/repo', combine_branch: 'refs/heads/feat/a/b', base_branch: 'refs/heads/master' });
    expect(r).toEqual([{ kind: 'compare', label: 'Compare master…feat/a/b', route: '/combine/repos/org/repo/compare?base=master&head=feat%2Fa%2Fb' }]);
  });

  it('omits base when base_branch is unset', () => {
    expect(routes({ combine_repo: 'flow', combine_branch: 'feat/x' })[0]!.route).toBe('/combine/repos/flow/compare?head=feat%2Fx');
  });

  it('builds local and upstream PR routes from numbers or numeric strings', () => {
    const r = routes({ combine_repo: 'flow', combine_pr_number: '12', github_pr_number: 57 });
    expect(r.map((x) => x.route)).toEqual(['/combine/repos/flow/pulls/12', '/combine/repos/flow/upstream/pulls/57']);
    expect(routes({ combine_repo: 'flow', combine_pr_number: 'abc', github_pr_number: 0 })).toEqual([]);
  });

  it('validates, lowercases and deduplicates commit SHAs', () => {
    const sha = 'ABCDEF0123456789ABCDEF0123456789ABCDEF01';
    const r = routes(
      { combine_repo: 'flow', approved_commit: 'deadbeef', published_commit: sha, github_pr_merge_sha: '1234567' },
      { approved_commit: sha.toLowerCase() }
    );
    expect(r).toEqual([
      { kind: 'commit', label: 'Approved / Published abcdef0', route: `/combine/repos/flow/commits/${sha.toLowerCase()}` },
      { kind: 'commit', label: 'Merge commit 1234567', route: '/combine/repos/flow/commits/1234567' },
    ]);
    expect(routes({ combine_repo: 'flow', published_commit: 'xyz1234', github_pr_merge_sha: 'abc' })).toEqual([]);
  });

  it('falls back to fields.approved_commit when the top-level one is missing', () => {
    expect(routes({ combine_repo: 'flow', approved_commit: 'cafebabe' })[0]!.route).toBe('/combine/repos/flow/commits/cafebabe');
  });

  it('uses the instance combine config for the repo', () => {
    const r = routes({ combine_branch: 'x' }, {}, { integration_configs: [{ adapter_type: 'combine', config: { repo: 'org/flow' } }] });
    expect(r[0]!.route).toBe('/combine/repos/org/flow/compare?head=x');
  });

  it('surfaces github_pr_url as an external link, deduplicated against external links', () => {
    const url = 'https://github.com/Work-Fort/Flow/pull/57';
    expect(buildCombineLinks({ fields: { github_pr_url: url } }).external).toEqual([{ label: 'GitHub PR', url }]);
    expect(buildCombineLinks({ fields: { github_pr_url: url } }, null, [{ url }]).external).toEqual([]);
    expect(buildCombineLinks({ fields: { github_pr_url: 'javascript:alert(1)' } }).external).toEqual([]);
  });
});

describe('openCombineRoute', () => {
  afterEach(() => vi.restoreAllMocks());
  it('dispatches workfort:open-route with the route as detail', () => {
    const seen: unknown[] = [];
    const h = (e: Event) => seen.push((e as CustomEvent).detail);
    window.addEventListener('workfort:open-route', h);
    openCombineRoute('/combine/repos/flow/pulls/1');
    window.removeEventListener('workfort:open-route', h);
    expect(seen).toEqual(['/combine/repos/flow/pulls/1']);
  });
});
