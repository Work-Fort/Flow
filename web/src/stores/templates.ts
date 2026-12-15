// SPDX-License-Identifier: Apache-2.0
import { flowAPI } from '../client';

export interface StepApproval {
  mode: string;
  required_approvers: number;
  approver_role_id: string;
  rejection_step_id?: string;
  no_self_approval?: boolean;
}

export interface Step {
  id: string;
  template_id: string;
  key: string;
  name: string;
  type: 'task' | 'gate' | string;
  position: number;
  approval?: StepApproval;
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
