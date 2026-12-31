// SPDX-License-Identifier: Apache-2.0
// The step of a work item, as a dot and its name: the same on every screen.
import { stepTone, toneColor } from '../lib/step-tone';
import { stepName, type Template } from '../stores/templates';

export function StepState(props: { template: Template | null | undefined; stepId: string; 'data-testid'?: string }) {
  return (
    <void-state color={toneColor(stepTone(props.template, props.stepId))} data-step={props.stepId} data-testid={props['data-testid']}>
      {stepName(props.template, props.stepId)}
    </void-state>
  );
}
