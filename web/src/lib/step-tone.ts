// SPDX-License-Identifier: Apache-2.0
// The tone of a step. The daemon sends it with search results; screens that
// have the template derive the same one (`stepTone` in refs_diagram.go).
import { orderedSteps, type Template } from '../stores/templates';
import { isBlockedStep } from './blocked-step';
import { isTerminalStep } from './planning';

export type StepTone = 'neutral' | 'info' | 'success' | 'warning' | 'danger';

const NEGATIVE_STEP = /denied|declined|rejected|revoked|failed|cancelled|canceled|superseded|dropped/i;

/** Steps that wait for someone although they are a template's first step. */
const ACTION_STEPS = ['stp_ha_open'];

export function stepTone(t: Template | null | undefined, stepId: string): StepTone {
  const steps = orderedSteps(t);
  const step = steps.find((s) => s.id === stepId);
  if (!step) return 'neutral';
  if (isBlockedStep(step.id)) return 'danger';
  if (step.type === 'gate' || ACTION_STEPS.includes(step.id)) return 'warning';
  if (steps[0].id === step.id) return 'neutral';
  if (isTerminalStep(t, step.id)) return NEGATIVE_STEP.test(`${step.key} ${step.name}`) ? 'danger' : 'success';
  return 'info';
}

/** `<void-state color>` of a step tone. */
export function toneColor(tone: string | undefined): 'default' | 'info' | 'success' | 'warning' | 'error' {
  switch (tone) {
    case 'info':
      return 'info';
    case 'success':
      return 'success';
    case 'warning':
      return 'warning';
    case 'danger':
      return 'error';
    default:
      return 'default';
  }
}
