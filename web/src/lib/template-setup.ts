// SPDX-License-Identifier: Apache-2.0
// Setting up an imported workflow template: what somebody here has to choose,
// and the template, rules and configs with those choices in them. Flow puts
// "slot:<key>" where a template or a suggested rule still needs one.
import type { JobBuildProfile, Repo } from '@workfort/proto';
import type { IntegrationConfig } from '../stores/instances';
import type { IntegrationHook, StarterRule, Step, Template, TemplateSlot, Transition } from '../stores/templates';

/** What a slot is filled with. */
export type Binding =
  | { kind: 'role'; id: string }
  /** One person in place of a role; only where `personMayDecide`. */
  | { kind: 'person'; principal: string }
  | { kind: 'agent'; principal: string; handle: string }
  | { kind: 'channel'; name: string }
  | { kind: 'job'; document: JobDocument };

export type Bindings = Record<string, Binding | undefined>;

export interface JobDocument {
  build: { profile: string; repo: string; ref: string };
}

const slotRef = (key: string) => `slot:${key}`;
const slotKey = (value: unknown): string | undefined =>
  typeof value === 'string' && value.startsWith('slot:') ? value.slice('slot:'.length) : undefined;

/** A hook's config; some come as a JSON string. */
function configOf(h: IntegrationHook): Record<string, unknown> {
  let config = h.config;
  if (typeof config === 'string') {
    try {
      config = JSON.parse(config);
    } catch {
      return {};
    }
  }
  return config && typeof config === 'object' ? (config as Record<string, unknown>) : {};
}

/** The slots that are still empty in the template itself. */
function emptyInTemplate(t: Template): Set<string> {
  const refs: unknown[] = [
    ...(t.steps ?? []).flatMap((s) => [s.approval?.approver_role_id, s.timed_wake?.agent_id]),
    ...(t.transitions ?? []).map((tr) => tr.required_role_id),
    ...(t.integration_hooks ?? []).flatMap((h) => [configOf(h).channel, configOf(h).job]),
  ];
  return new Set(refs.flatMap((r) => slotKey(r) ?? []));
}

/** The slots that the suggested rules name. They are chosen anew for every board. */
function usedInRules(rules: StarterRule[]): Set<string> {
  const refs = rules.flatMap((r) => r.do.flatMap((a) => [a.post?.channel, ...(a.post?.mentions ?? []), a.gate_card?.channel, a.wake?.agent_id]));
  return new Set(refs.flatMap((r) => slotKey(r) ?? []));
}

/**
 * The slots to ask for. What the template has already is shared with its
 * other boards, so it isn't asked again; with `hasBoards`, neither is an
 * optional choice that would change those boards.
 */
export function openSlots(t: Template, hasBoards: boolean): TemplateSlot[] {
  const empty = emptyInTemplate(t);
  const rules = usedInRules(t.starter_rules ?? []);
  return (t.slots ?? []).filter((s) => rules.has(s.key) || (empty.has(s.key) && !(hasBoards && s.optional)));
}

const closes = (t: Template, transitionId: string) =>
  (t.integration_hooks ?? []).some((h) => h.transition_id === transitionId && h.action === 'close_without_publishing');

/**
 * Whether one person can stand in for the role of a slot. A gate can name its
 * approvers, a transition can't: without its role anyone could take it. So
 * every use must be a gate that one approval opens, or a way out of such a
 * gate that needs that approval anyway.
 */
export function personMayDecide(t: Template, key: string): boolean {
  const ref = slotRef(key);
  const gates = new Set((t.steps ?? []).filter((s) => s.type === 'gate' && s.approval?.approver_role_id === ref).map((s) => s.id));
  if (gates.size === 0) return false;
  return (
    (t.steps ?? []).every((s) => !gates.has(s.id) || s.approval!.required_approvers === 1) &&
    (t.transitions ?? []).every((tr) => (gates.has(tr.from_step_id) ? !closes(t, tr.id) : tr.required_role_id !== ref))
  );
}

/** The parts of a template to send back with the choices in them; undefined when nothing changes. */
export interface TemplatePatch {
  steps?: Omit<Step, 'template_id'>[];
  transitions?: Omit<Transition, 'template_id'>[];
  integration_hooks?: IntegrationHook[];
}

/** Applies `fill` to each entry; undefined when it changed none. */
function changed<T>(list: T[] | null | undefined, fill: (entry: T) => T): T[] | undefined {
  const next = (list ?? []).map(fill);
  return next.some((entry, i) => entry !== list![i]) ? next : undefined;
}

// PATCH takes no template_id in steps and transitions.
function bare<T extends { template_id?: string }>(entry: T): Omit<T, 'template_id'> {
  const { template_id: _, ...rest } = entry;
  return rest;
}

/** Fills the template's empty slots. One without a choice stays as it is, and what needs it stays off. */
export function fillTemplate(t: Template, bindings: Bindings): TemplatePatch | undefined {
  const chosen = (ref: unknown) => {
    const key = slotKey(ref);
    return key === undefined ? undefined : bindings[key];
  };
  const steps = changed(t.steps, (s) => {
    const decider = chosen(s.approval?.approver_role_id);
    const agent = chosen(s.timed_wake?.agent_id);
    let next = s;
    if (decider?.kind === 'role') next = { ...next, approval: { ...s.approval!, approver_role_id: decider.id } };
    if (decider?.kind === 'person') next = { ...next, approval: { ...s.approval!, approver_role_id: '', allowed_approvers: [decider.principal] } };
    if (agent?.kind === 'agent') next = { ...next, timed_wake: { ...s.timed_wake!, agent_id: agent.principal } };
    return next;
  });
  const transitions = changed(t.transitions, (tr) => {
    const role = chosen(tr.required_role_id);
    if (role?.kind === 'role') return { ...tr, required_role_id: role.id };
    return role?.kind === 'person' ? { ...tr, required_role_id: '' } : tr;
  });
  const hooks = changed(t.integration_hooks, (h) => {
    const config = configOf(h);
    const channel = chosen(config.channel);
    const job = chosen(config.job);
    if (channel?.kind === 'channel') return { ...h, config: { ...config, channel: channel.name } };
    return job?.kind === 'job' ? { ...h, config: { ...config, job: job.document } } : h;
  });
  if (!steps && !transitions && !hooks) return undefined;
  return {
    ...(steps && { steps: steps.map(bare) }),
    ...(transitions && { transitions: transitions.map(bare) }),
    ...(hooks && { integration_hooks: hooks }),
  };
}

/**
 * The suggested rules for a new board. An action whose channel or agent was
 * left empty is left out, and so is a rule that has no other.
 */
export function fillRules(rules: StarterRule[], bindings: Bindings): StarterRule[] {
  const channel = (ref: string | undefined) => {
    const key = slotKey(ref);
    if (key === undefined) return ref;
    const b = bindings[key];
    return b?.kind === 'channel' ? b.name : null;
  };
  const agent = (ref: string, field: 'principal' | 'handle') => {
    const key = slotKey(ref);
    if (key === undefined) return ref;
    const b = bindings[key];
    return b?.kind === 'agent' ? b[field] : null;
  };
  return rules.flatMap((r) => {
    const actions = r.do.flatMap((a): StarterRule['do'] => {
      if (a.post) {
        const to = channel(a.post.channel);
        const mentions = a.post.mentions?.flatMap((m) => agent(m, 'handle') ?? []);
        return to === null ? [] : [{ ...a, post: { ...a.post, channel: to, mentions } }];
      }
      if (a.gate_card) {
        const to = channel(a.gate_card.channel);
        return to === null ? [] : [{ ...a, gate_card: { ...a.gate_card, channel: to } }];
      }
      if (a.wake) {
        const who = agent(a.wake.agent_id, 'principal');
        return who === null ? [] : [{ ...a, wake: { ...a.wake, agent_id: who } }];
      }
      return [a];
    });
    return actions.length > 0 ? [{ ...r, do: actions }] : [];
  });
}

const forgeHooks = (t: Template) => (t.integration_hooks ?? []).filter((h) => h.adapter_type === 'git-forge');

/** Whether the board needs a repository. */
export const needsRepository = (t: Template) => forgeHooks(t).length > 0;

/** "OWNER/REPO" of a repository's upstream on GitHub. */
export function githubRepo(repo: Repo): string | undefined {
  return /^(?:https:\/\/github\.com\/|(?:ssh:\/\/)?git@github\.com[:/])([^/\s]+\/[^/\s]+?)(?:\.git)?\/?$/i.exec(repo.upstreamUrl)?.[1];
}

/** The repositories that the template's hooks can work with: pull requests and issues are those of GitHub. */
export function usableRepos(t: Template, repos: Repo[]): Repo[] {
  const onGitHub = forgeHooks(t).some((h) => ['open_pr', 'merge_pr', 'comment_issue', 'close_issue'].includes(h.action));
  return repos.filter((r) => !r.hidden && (!onGitHub || !!githubRepo(r)));
}

/** What the board's hooks read its repository from. */
export function repoConfigs(repo: Repo): IntegrationConfig[] {
  const upstream = githubRepo(repo);
  // Flow reads the base branch of a hand-in from the github config, whatever the repository's upstream.
  const github = { ...(upstream && { repo: upstream }), ...(repo.defaultBranch && { default_base: repo.defaultBranch }) };
  return [
    { adapter_type: 'combine', config: { repo: repo.name } },
    ...(Object.keys(github).length > 0 ? [{ adapter_type: 'github', config: github }] : []),
  ];
}

const isName = (ref: string) => /^[\w./-]+$/.test(ref);

/**
 * The jobs that run without further settings: a build profile with each of
 * its repositories. A workflow about code builds the item's branch, another
 * one a branch that the profile names.
 */
export function jobChoices(t: Template, profiles: JobBuildProfile[]): { label: string; document: JobDocument }[] {
  const onBranch = forgeHooks(t).some((h) => h.action === 'require_commits' || h.action === 'publish_branch');
  return profiles.flatMap((p) => {
    if (Object.values(p.params).some((param) => param.default === undefined)) return [];
    const names = p.refs.filter(isName);
    const ref = onBranch
      ? p.refs.some((r) => !isName(r)) && '{{field.combine_branch}}'
      : (names.find((r) => r === 'main' || r === 'master') ?? names[0]);
    if (!ref) return [];
    const repos = Object.keys(p.repos).sort();
    return repos.map((repo) => ({ label: repos.length > 1 ? `${p.name} (${repo})` : p.name, document: { build: { profile: p.name, repo, ref } } }));
  });
}
