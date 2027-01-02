// SPDX-License-Identifier: Apache-2.0
// What a workflow may do, who does what and when, worked out from its bundle.
// The sentences are the approved design's (#workfort-architecture#3499), the
// same as in the store.
import type { WorkflowBundle, WorkflowBundleRuleAction } from '@workfort/proto';

/** What an action is called, in the order of the list. Those that need care come last. */
const SENTENCES: ReadonlyMap<string, string> = new Map([
  ['wake', 'Start agents'],
  ['timed_wake', 'Start agents at a set time'],
  ['restart_worker', 'Start an agent’s work again'],
  ['memory_review', 'Start a memory review'],
  ['post_message', 'Send messages in Chat'],
  ['gate_card', 'Ask for a decision in Chat'],
  ['create_item', 'Add work items'],
  ['transition', 'Move work items to another step'],
  ['update_fields', 'Change details of work items'],
  ['link', 'Connect work items'],
  ['require_reason', 'Ask for a reason before moving on'],
  ['rework_open_pr', 'Send work back while its pull request is open'],
  ['rework_from_review', 'Send work back after a review'],
  ['close_without_publishing', 'Close work items without publishing'],
  ['require_commits', 'Checks that there is new code before moving on'],
  ['publish_branch', 'Upload code to the code host'],
  ['open_pr', 'Open a pull request'],
  ['comment_issue', 'Comment on issues and pull requests'],
  ['close_issue', 'Close issues'],
  ['merge_pr', 'Merge code'],
  ['promote_release', 'Publish a release, only after somebody approved it'],
  ['submit_job', 'Run a job in Compute'],
]);
const ORDER = [...SENTENCES.keys()];
const CAREFUL: ReadonlySet<string> = new Set(['merge_pr', 'promote_release', 'submit_job']);

/** An action without a sentence is shown by its name, and never left out. */
export const sentenceOf = (action: string) => SENTENCES.get(action) ?? action;
/** Whether an action has the yellow sign: also one that this version doesn't know. */
export const isCareful = (action: string) => CAREFUL.has(action) || !SENTENCES.has(action);

/** The action names of one action of a rule. A mention in a message starts an agent, too. */
function ruleActions({ kind }: WorkflowBundleRuleAction): string[] {
  switch (kind.case) {
    case 'createItem': return ['create_item'];
    case 'updateFields': return ['update_fields'];
    case 'post': return kind.value.mentionSlots.length ? ['post_message', 'wake'] : ['post_message'];
    case 'gateCard': return ['gate_card'];
    case 'restartWorker': return ['restart_worker'];
    case undefined: return [];
    default: return [kind.case]; // transition, link, wake
  }
}

/** What happens by itself when a transition is taken. */
const moveActions = (bundle: WorkflowBundle, transition: string): string[] =>
  bundle.hooks.filter((h) => h.transition === transition).flatMap((h) => (h.mentionField ? [h.action, 'wake'] : [h.action]));

export interface Ability {
  action: string;
  sentence: string;
  careful: boolean;
  /** Where it happens, such as "At 2 of 4 steps". */
  where: string;
}

/** Everything a workflow may do: each action once. */
export function abilitiesOf(bundle: WorkflowBundle): Ability[] {
  const found = new Map<string, { steps: Set<string>; byRule: boolean }>();
  const at = (action: string) => {
    if (!found.has(action)) found.set(action, { steps: new Set(), byRule: false });
    return found.get(action)!;
  };
  for (const s of bundle.steps) if (s.timedWake) at('timed_wake').steps.add(s.key);
  for (const t of bundle.transitions) for (const action of moveActions(bundle, t.key)) at(action).steps.add(t.fromStep);
  for (const rule of bundle.starterRules) {
    for (const action of rule.actions.flatMap(ruleActions)) at(action).byRule = true;
    if (rule.failureNotice) at('post_message').byRule = true;
  }
  // An unknown one comes before those that are known to need care.
  const rank = (action: string) => (SENTENCES.has(action) ? ORDER.indexOf(action) : ORDER.indexOf('merge_pr') - 0.5);
  return [...found]
    .sort(([a], [b]) => rank(a) - rank(b))
    .map(([action, { steps, byRule }]) => ({
      action,
      sentence: sentenceOf(action),
      careful: isCareful(action),
      where: (byRule ? 'At any step' : `At ${steps.size} of ${bundle.steps.length} steps`) + (action === 'submit_job' ? '. Nothing runs until you choose the job.' : ''),
    }));
}

/** The abilities in one line, such as "Start agents, send messages, run a job". */
export function abilitySummary(abilities: readonly Ability[]): string {
  const short = abilities.map(({ action }) => sentenceOf(action === 'timed_wake' ? 'wake' : action).replace(/ in (?:Chat|Compute)$|,.*$/, ''));
  return [...new Set(short)].map((text, i) => (i === 0 ? text : text.charAt(0).toLowerCase() + text.slice(1))).join(', ');
}

/** Where the texts are that an agent is started with. */
export function instructionsOf(bundle: WorkflowBundle): string[] {
  return [
    ...bundle.steps.flatMap((s, i) => (s.timedWake?.prompt ? [`steps[${i}].timed_wake.prompt`] : [])),
    ...bundle.hooks.flatMap((h, i) => (h.mentionField && h.text ? [`hooks[${i}].text`] : [])),
    ...bundle.starterRules.flatMap((rule, i) =>
      rule.actions.flatMap(({ kind }, j) => {
        if (kind.case === 'wake') return [`starter_rules[${i}].actions[${j}].wake.prompt`];
        return kind.case === 'post' && kind.value.mentionSlots.length ? [`starter_rules[${i}].actions[${j}].post.text`] : [];
      })),
  ];
}

/** When a rule runs. An event without words is shown by its name. */
const EVENTS: ReadonlyMap<string, string> = new Map([
  ['item.created', 'When a work item is added'],
  ['item.entered_step', 'When a work item enters a step'],
  ['item.left_step', 'When a work item leaves a step'],
  ['item.unblocked', 'When a work item can go on'],
  ['item.stale', 'When a work item has not moved for a while'],
  ['gate.approved', 'When somebody approves'],
  ['gate.rejected', 'When somebody declines'],
  ['instance.idle', 'When few work items are left'],
  ['schedule', 'At set times'],
  ['upstream.release.ready', 'When a release is ready'],
  ['upstream.release.failed', 'When a release fails'],
  ['upstream.issue.opened', 'When somebody opens an issue'],
]);
export const eventName = (on: string) =>
  EVENTS.get(on) ?? (on.startsWith('upstream.pull_request.') ? 'When a pull request changes' : on.startsWith('upstream.ci.') ? 'When automatic checks report something' : on);

/**
 * A text without raw code: `{{item.title}}` is "[title]". One with a filter
 * stays as it is, because a filter can bring words of its own.
 */
export const readable = (text: string) =>
  text.replace(/\{\{\s*(?:[A-Za-z_][\w-]*\.)*([A-Za-z_][\w-]*)\s*\}\}/g, (_, name: string) => `[${name.replaceAll('_', ' ')}]`);

/** Something that happens by itself. */
export interface Effect {
  action: string;
  /** What the slot for it stands for, such as the channel. */
  who?: string;
  /** What is sent. */
  text?: string;
}

export interface StepFacts {
  name: string;
  approval?: { who: string; count: number; rules: string[]; rejected?: string };
  /** Who starts here at a set time; empty for nobody in particular. */
  timed?: string;
  moves: { name: string; to: string; who?: string; condition: boolean; effects: Effect[] }[];
}

/** Every step in order, with who does what there. */
export function stepsOf(bundle: WorkflowBundle): StepFacts[] {
  const slots = new Map(bundle.slots.map((s) => [s.key, s.label || s.key]));
  const stepName = (key: string) => bundle.steps.find((s) => s.key === key)?.name;
  return bundle.steps.map(({ key, name, approval, timedWake }) => ({
    name,
    approval: approval && {
      who: slots.get(approval.approverRoleSlot) ?? 'Anybody',
      count: approval.requiredApprovers,
      rules: [
        ...(approval.mode === 'unanimous' ? ['Everybody has to agree'] : []),
        ...(approval.humanOnly ? ['Only people can decide'] : []),
        ...(approval.noSelfApproval ? ['Nobody can approve their own work'] : []),
        ...(approval.requireSignature ? ['Needs a signature'] : []),
        ...(approval.allowNonApproverClose ? ['Others can close it without a decision'] : []),
      ],
      rejected: stepName(approval.rejectionStep),
    },
    timed: timedWake && (slots.get(timedWake.agentSlot) ?? ''),
    moves: bundle.transitions.filter((t) => t.fromStep === key).map((t) => ({
      name: t.name,
      to: stepName(t.toStep) ?? t.toStep,
      who: slots.get(t.requiredRoleSlot),
      condition: !!t.guard,
      effects: bundle.hooks.filter((h) => h.transition === t.key).flatMap((h): Effect[] => [
        { action: h.action, who: slots.get(h.channelSlot || h.jobSlot), text: h.text || undefined },
        ...(h.mentionField ? [{ action: 'wake' }] : []),
      ]),
    })),
  }));
}

/** The suggested rules: when each runs and what it does. */
export const rulesOf = (bundle: WorkflowBundle): { name: string; when: string; actions: string[] }[] =>
  bundle.starterRules.map((r) => ({ name: r.key.replace(/[_-]+/g, ' ').replace(/^./, (c) => c.toUpperCase()), when: eventName(r.on), actions: [...new Set(r.actions.flatMap(ruleActions))] }));
