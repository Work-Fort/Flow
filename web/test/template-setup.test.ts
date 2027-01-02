// SPDX-License-Identifier: Apache-2.0
import { create } from '@bufbuild/protobuf';
import { JobBuildProfileSchema, RepoSchema } from '@workfort/proto';
import { describe, expect, it } from 'vitest';
import { fillRules, fillTemplate, githubRepo, jobChoices, needsRepository, openSlots, personMayDecide, repoConfigs, usableRepos } from '../src/lib/template-setup';
import type { Template } from '../src/stores/templates';
import { purchases } from './purchases';

const keys = (t: Template, hasBoards = false) => openSlots(t, hasBoards).map((s) => s.key);
const person = { kind: 'person', principal: 'usr_1' } as const;
const role = { kind: 'role', id: 'role_1' } as const;
const agent = { kind: 'agent', principal: 'agt_1', handle: 'helper' } as const;
const channel = { kind: 'channel', name: 'purchases' } as const;

describe('openSlots', () => {
  it('asks for everything that is empty, and for a second board only what it needs', () => {
    expect(keys(purchases())).toEqual(['manager', 'finance', 'buyer', 'news', 'checks']);
    // With a board, an optional choice would change that board too.
    expect(keys(purchases(), true)).toEqual(['manager', 'finance', 'buyer', 'news']);
  });

  it('asks again only for what the suggested rules name', () => {
    const t = purchases();
    const filled = { ...t, ...fillTemplate(t, { manager: role, finance: role, buyer: agent, news: channel }) } as Template;
    expect(keys(filled, true)).toEqual(['buyer', 'news']);
  });
});

describe('personMayDecide', () => {
  it('is true only where the gate itself can name the person', () => {
    const t = purchases();
    expect(personMayDecide(t, 'manager')).toBe(true);
    // Only a transition has this role: without it anyone could take the transition.
    expect(personMayDecide(t, 'finance')).toBe(false);
  });

  it('is false when the gate needs two approvals, or can be left by a close', () => {
    const two = purchases();
    two.steps![1]!.approval!.required_approvers = 2;
    expect(personMayDecide(two, 'manager')).toBe(false);
    const closing = purchases();
    closing.integration_hooks!.push({ transition_id: 'trn_2', adapter_type: 'flow', action: 'close_without_publishing' });
    expect(personMayDecide(closing, 'manager')).toBe(false);
  });

  it('is false when the role also guards a transition elsewhere', () => {
    const t = purchases();
    t.transitions![0]!.required_role_id = 'slot:manager';
    expect(personMayDecide(t, 'manager')).toBe(false);
  });
});

describe('fillTemplate', () => {
  it('puts a role in the gate and its transitions', () => {
    const p = fillTemplate(purchases(), { manager: role, finance: { kind: 'role', id: 'role_2' } })!;
    expect(p.steps![1]!.approval).toMatchObject({ approver_role_id: 'role_1' });
    expect(p.transitions!.map((t) => t.required_role_id)).toEqual(['role_2', 'role_1']);
    expect(p.integration_hooks).toBeUndefined();
    // PATCH refuses template_id there.
    expect([...p.steps!, ...p.transitions!].some((e) => 'template_id' in e)).toBe(false);
  });

  it('names a person as the only approver', () => {
    const p = fillTemplate(purchases(), { manager: person })!;
    expect(p.steps![1]!.approval).toMatchObject({ approver_role_id: '', allowed_approvers: ['usr_1'] });
    expect(p.transitions!.map((t) => t.required_role_id)).toEqual(['slot:finance', '']);
  });

  it('fills agents, channels and jobs, and leaves an empty slot as it is', () => {
    const document = { build: { profile: 'ci', repo: 'shop', ref: 'main' } };
    const p = fillTemplate(purchases(), { buyer: agent, news: channel })!;
    expect(p.steps![0]!.timed_wake!.agent_id).toBe('agt_1');
    expect(p.integration_hooks!.map((h) => h.config)).toEqual([{}, { channel: 'purchases', template: 'Ordered' }, { job: 'slot:checks' }]);
    expect(fillTemplate(purchases(), { checks: { kind: 'job', document } })!.integration_hooks![2]!.config).toEqual({ job: document });
  });

  it('has nothing to send without a choice', () => {
    expect(fillTemplate(purchases(), {})).toBeUndefined();
  });
});

describe('fillRules', () => {
  const rules = purchases().starter_rules!;
  it('fills channels, mentions and agents', () => {
    expect(fillRules(rules, { buyer: agent, news: channel })).toEqual([
      { key: 'ask', on: 'item.entered_step', do: [{ post: { channel: 'purchases', mentions: ['helper', 'sam'], text: 'Hi' } }, { wake: { agent_id: 'agt_1', prompt: 'Go' } }] },
      { key: 'note', do: [{ update_fields: { fields: { a: 'b' } } }] },
    ]);
  });
  it('leaves out actions without a target and rules without actions', () => {
    expect(fillRules(rules, { news: channel })[0]!.do).toEqual([{ post: { channel: 'purchases', mentions: ['sam'], text: 'Hi' } }]);
    expect(fillRules(rules, {}).map((r) => r.key)).toEqual(['note']);
  });
});

describe('repositories', () => {
  const repo = (name: string, upstreamUrl = '', more = {}) => create(RepoSchema, { name, upstreamUrl, ...more });
  const forge = (...actions: string[]): Template => ({ ...purchases(), integration_hooks: actions.map((action) => ({ transition_id: 't', adapter_type: 'git-forge', action })) });

  it('is needed only with a git-forge hook', () => {
    expect(needsRepository(purchases())).toBe(true);
    expect(needsRepository(forge())).toBe(false);
  });
  it('reads OWNER/REPO from the usual addresses of GitHub', () => {
    for (const url of ['https://github.com/acme/shop', 'https://github.com/acme/shop.git', 'git@github.com:acme/shop.git', 'ssh://git@github.com/acme/shop']) {
      expect(githubRepo(repo('shop', url))).toBe('acme/shop');
    }
    expect(githubRepo(repo('shop', 'https://example.com/acme/shop'))).toBeUndefined();
  });
  it('offers only repositories on GitHub when pull requests are needed', () => {
    const all = [repo('shop', 'https://github.com/acme/shop'), repo('notes'), repo('old', '', { hidden: true })];
    expect(usableRepos(forge('require_commits'), all).map((r) => r.name)).toEqual(['shop', 'notes']);
    expect(usableRepos(forge('merge_pr'), all).map((r) => r.name)).toEqual(['shop']);
  });
  it('configures Combine, and GitHub with the base branch', () => {
    expect(repoConfigs(repo('shop', 'https://github.com/acme/shop', { defaultBranch: 'main' }))).toEqual([
      { adapter_type: 'combine', config: { repo: 'shop' } },
      { adapter_type: 'github', config: { repo: 'acme/shop', default_base: 'main' } },
    ]);
    expect(repoConfigs(repo('notes'))).toEqual([{ adapter_type: 'combine', config: { repo: 'notes' } }]);
  });
});

describe('jobChoices', () => {
  const profile = (name: string, refs: string[], repos: string[], params = {}) =>
    create(JobBuildProfileSchema, { name, refs, repos: Object.fromEntries(repos.map((r) => [r, `https://example.com/${r}`])), params });
  const plain = { ...purchases(), integration_hooks: [] };

  it('offers what runs without further settings, once per repository', () => {
    const jobs = jobChoices(plain, [profile('ci', ['dev', 'main'], ['b', 'a']), profile('ask', ['main'], ['a'], { v: {} }), profile('glob', ['feat/*'], ['a'])]);
    expect(jobs.map((j) => j.label)).toEqual(['ci (a)', 'ci (b)']);
    expect(jobs[0]!.document).toEqual({ build: { profile: 'ci', repo: 'a', ref: 'main' } });
  });
  it("builds the item's branch in a workflow about code", () => {
    const jobs = jobChoices(purchases(), [profile('ci', ['main', 'feat/*'], ['a']), profile('release', ['main'], ['a'])]);
    expect(jobs).toEqual([{ label: 'ci', document: { build: { profile: 'ci', repo: 'a', ref: '{{field.combine_branch}}' } } }]);
  });
});
