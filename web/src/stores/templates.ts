// SPDX-License-Identifier: Apache-2.0
import { flowAPI } from '../client';

export interface StepApproval {
  mode: string;
  required_approvers: number;
  approver_role_id: string;
  rejection_step_id?: string;
  no_self_approval?: boolean;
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
  transition_id: string;
  adapter_type: string;
  action: string;
}

export interface Template {
  id: string;
  name: string;
  description: string;
  version: number;
  steps: Step[] | null;
  transitions: Transition[] | null;
  integration_hooks?: IntegrationHook[] | null;
  ui_config?: unknown;
  created_at: string;
  updated_at: string;
}

export function fetchTemplate(id: string): Promise<Template> {
  return flowAPI.get<Template>(`/v1/templates/${encodeURIComponent(id)}`);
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

/** Whether the server refuses this transition without a reason. */
export function requiresReason(t: Template | null | undefined, transitionId: string): boolean {
  return (t?.integration_hooks ?? []).some(
    (h) => h.transition_id === transitionId && h.action === 'close_without_publishing'
  );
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
