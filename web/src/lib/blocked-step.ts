// SPDX-License-Identifier: Apache-2.0
// The blocked step of the built-in human-action template: an item there waits
// for someone other than its assignee.
import type { Transition } from '../stores/templates';

/** The same step as `HumanActionBlockedStepID` in internal/domain/blocked_step.go. */
export const BLOCKED_STEP = 'stp_ha_blocked';

export const isBlockedStep = (stepId: string | undefined) => stepId === BLOCKED_STEP;

/** Whether a move blocks the item: it asks what the item waits for, in a window of its own. */
export const isBlockMove = (tr: Pick<Transition, 'to_step_id'>) => isBlockedStep(tr.to_step_id);
