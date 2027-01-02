// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { stepTone, toneColor } from '../src/lib/step-tone';
import type { Template } from '../src/stores/templates';

const step = (id: string, name: string, position: number, type = 'task') => ({ id, template_id: 't', key: id, name, type, position });
const tpl = {
  id: 't',
  steps: [step('done', 'Done', 3), step('todo', 'To Do', 0), step('doing', 'Doing', 1), step('review', 'Review', 2, 'gate'), step('no', 'Declined or Superseded', 4)],
  transitions: [['todo', 'doing'], ['doing', 'review'], ['review', 'done'], ['todo', 'no']].map(([a, b]) => ({ id: a + b, template_id: 't', key: a, name: a, from_step_id: a, to_step_id: b })),
} as unknown as Template;

describe('step tone', () => {
  it('is the one the daemon derives for search results', () => {
    expect(['todo', 'doing', 'review', 'done', 'no'].map((id) => stepTone(tpl, id))).toEqual(['neutral', 'info', 'warning', 'success', 'danger']);
    const action = { ...tpl, steps: [step('stp_ha_open', 'Open', 0)] } as unknown as Template;
    expect(stepTone(action, 'stp_ha_open')).toBe('warning');
    const waits = { ...tpl, steps: [step('stp_ha_open', 'Open', 0), step('stp_ha_blocked', 'Blocked', 1)] } as unknown as Template;
    expect(stepTone(waits, 'stp_ha_blocked')).toBe('danger');
  });

  it('is neutral while the template or the step is unknown', () => {
    expect(stepTone(undefined, 'todo')).toBe('neutral');
    expect(stepTone(tpl, 'gone')).toBe('neutral');
  });

  it('maps to a colour', () => {
    expect(toneColor('danger')).toBe('error');
    expect(toneColor('success')).toBe('success');
    expect(toneColor(undefined)).toBe('default');
  });
});
