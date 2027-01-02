// SPDX-License-Identifier: Apache-2.0
import { flowAPI } from '../client';
import { isBlockMove } from '../lib/blocked-step';
import type { TemplatePatch } from '../lib/template-setup';

export interface StepApproval {
  mode: string;
  required_approvers: number;
  approver_role_id: string;
  rejection_step_id?: string;
  no_self_approval?: boolean;
  /** Only a person who signed in themselves may decide. */
  human_only?: boolean;
  /** When set, the only principals or usernames that may decide. */
  allowed_approvers?: string[];
  /** Set when approvals are for one exact action (see stores/item-gate.ts). */
  subject?: { kind: string };
}

/** A step's timed wake: Flow arms a one-shot wake at `fields[at_field]` on entry. */
export interface StepTimedWake {
  at_field: string;
  /** Time of day (HH:MM UTC) used when the field holds a bare YYYY-MM-DD date. */
  default_time_utc?: string;
  agent_id?: string;
  prompt?: string;
  only_in_step?: boolean;
}

export interface Step {
  id: string;
  template_id: string;
  key: string;
  name: string;
  type: 'task' | 'gate' | string;
  position: number;
  approval?: StepApproval;
  timed_wake?: StepTimedWake;
}

export interface Transition {
  id: string;
  template_id: string;
  key: string;
  name: string;
  from_step_id: string;
  to_step_id: string;
  guard?: string;
  required_role_id?: string;
}

export interface IntegrationHook {
  id?: string;
  template_id?: string;
  transition_id: string;
  event?: string;
  adapter_type: string;
  action: string;
  config?: unknown;
}

/** Something that an imported workflow lets the fort choose (`workfort.flow.v1.WorkflowBundleSlot`). */
export interface TemplateSlot {
  key: string;
  /** "role", "agent", "channel" or "job". */
  kind: string;
  label?: string;
  description?: string;
  /** The workflow also works while it is empty. */
  optional?: boolean;
}

/** An action of a suggested rule; the kinds without a slot are passed on as they are. */
export interface StarterRuleAction {
  post?: { channel?: string; mentions?: string[]; [field: string]: unknown };
  gate_card?: { channel?: string; [field: string]: unknown };
  wake?: { agent_id: string; prompt: string };
  [kind: string]: unknown;
}

export interface StarterRule {
  key: string;
  do: StarterRuleAction[];
  [field: string]: unknown;
}

export interface Template {
  id: string;
  name: string;
  description: string;
  version: number;
  steps: Step[] | null;
  transitions: Transition[] | null;
  integration_hooks?: IntegrationHook[] | null;
  /** Only of an imported template, and only when it is read by itself. */
  slots?: TemplateSlot[];
  starter_rules?: StarterRule[];
  ui_config?: unknown;
  created_at: string;
  updated_at: string;
}

export function fetchTemplate(id: string): Promise<Template> {
  return flowAPI.get<Template>(`/v1/templates/${encodeURIComponent(id)}`);
}

export function patchTemplate(id: string, patch: TemplatePatch): Promise<Template> {
  return flowAPI.patch<Template>(`/v1/templates/${encodeURIComponent(id)}`, patch);
}

export function orderedSteps(t: Template | null | undefined): Step[] {
  return [...(t?.steps ?? [])].sort((a, b) => a.position - b.position);
}

export function stepName(t: Template | null | undefined, stepId: string): string {
  return t?.steps?.find((s) => s.id === stepId)?.name || stepId;
}

export function outgoingTransitions(t: Template | null | undefined, stepId: string): Transition[] {
  return (t?.transitions ?? []).filter((tr) => tr.from_step_id === stepId);
}

/** Whether a transition reads as a negative answer (decline, reject, …). */
export function isNegativeTransition(tr: Pick<Transition, 'key' | 'name'>): boolean {
  return /\b(declin|reject|deny|denied|cancel|abandon|close.without)/i.test(`${tr.key} ${tr.name}`);
}

/** Whether a move ends or turns down the work, so it is offered last. */
export function isDestructiveTransition(t: Template | null | undefined, tr: Transition): boolean {
  return isNegativeTransition(tr) || requiresReason(t, tr.id) || /^close\b/i.test(tr.name || tr.key);
}

/**
 * The move to offer first from a step: the one to the nearest later step,
 * else the first that is not destructive. Blocking the item is never it. A step whose moves are all
 * destructive has none, unless there is only one move at all.
 */
export function primaryTransition(t: Template | null | undefined, stepId: string): Transition | undefined {
  const all = outgoingTransitions(t, stepId);
  if (all.length === 1) return all[0];
  const position = (id: string) => t?.steps?.find((s) => s.id === id)?.position ?? 0;
  const from = position(stepId);
  const candidates = all.filter((tr) => !isDestructiveTransition(t, tr) && !isBlockMove(tr));
  const ahead = candidates
    .filter((tr) => position(tr.to_step_id) > from)
    .sort((a, b) => position(a.to_step_id) - position(b.to_step_id));
  return ahead[0] ?? candidates[0];
}

/** Whether the server refuses this transition without a reason. */
export function requiresReason(t: Template | null | undefined, transitionId: string): boolean {
  return (t?.integration_hooks ?? []).some(
    (h) => h.transition_id === transitionId && h.action === 'close_without_publishing'
  );
}

const REASON_ACTIONS = ['close_without_publishing', 'rework_open_pr', 'rework_from_review', 'require_reason'];

/** Whether the server refuses this transition without a reason, whatever the hook that says so. */
export function asksReason(t: Template | null | undefined, transitionId: string): boolean {
  return (t?.integration_hooks ?? []).some((h) => h.transition_id === transitionId && REASON_ACTIONS.includes(h.action));
}

/**
 * The one move that takes the work forward from a step: to the nearest later
 * step, and not one that closes or turns down the work. Undefined when every
 * move goes back or ends it.
 */
export function forwardTransition(t: Template | null | undefined, stepId: string): Transition | undefined {
  const position = (id: string) => t?.steps?.find((s) => s.id === id)?.position ?? 0;
  return outgoingTransitions(t, stepId)
    .filter((tr) => position(tr.to_step_id) > position(stepId) && !isDestructiveTransition(t, tr) && !asksReason(t, tr.id))
    .sort((a, b) => position(a.to_step_id) - position(b.to_step_id))[0];
}

/** The question for a move's reason: "Close Without Publishing" asks "Why close it without publishing?". */
export function reasonQuestion(move: string): string {
  // Names such as GitHub keep their capitals.
  const [verb, ...rest] = move.trim().split(/\s+/).map((w) => (/^[A-Z][a-z]*$/.test(w) ? w.toLowerCase() : w));
  return `Why ${[verb, 'it', ...rest].join(' ')}?`;
}

/** A timed-wake field a gate approval can set, with the step that reads it. */
export interface GateWakeField {
  at_field: string;
  step: Step;
  /** Whether a bare YYYY-MM-DD date is accepted (default_time_utc set). */
  allowsDate: boolean;
}

/**
 * The `timed_wake.at_field`s declared on the steps a gate leads to (rejection
 * targets excluded), once per field.
 */
export function gateWakeFields(t: Template | null | undefined, gateStepId: string): GateWakeField[] {
  const gate = t?.steps?.find((s) => s.id === gateStepId);
  const out: GateWakeField[] = [];
  const seen = new Set<string>();
  for (const tr of outgoingTransitions(t, gateStepId)) {
    if (gate?.approval?.rejection_step_id && tr.to_step_id === gate.approval.rejection_step_id) continue;
    const step = t?.steps?.find((s) => s.id === tr.to_step_id);
    const at = step?.timed_wake?.at_field;
    if (!step || !at || seen.has(at)) continue;
    seen.add(at);
    out.push({ at_field: at, step, allowsDate: !!step.timed_wake!.default_time_utc });
  }
  return out;
}
