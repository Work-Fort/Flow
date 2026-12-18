// SPDX-License-Identifier: Apache-2.0
import { describe, expect, it } from 'vitest';
import { approvalDraftEdited, buildApprovalPatch, initialApprovalDraft, wakeValueError } from '../src/lib/approval-fields';
import { gateWakeFields, type Template } from '../src/stores/templates';
import { isTimedWake, scheduleStatus, type Schedule } from '../src/stores/schedules';

describe('approval fields', () => {
  const fields = { wake_at: '2026-12-24T09:00:00Z', note: 'x' };

  it('prefills wake fields and builds no patch without edits', () => {
    const d = initialApprovalDraft(fields, ['wake_at', 'other_at']);
    expect(d).toEqual({ wake: { wake_at: '2026-12-24T09:00:00Z', other_at: '' }, adhoc: [] });
    expect(buildApprovalPatch(fields, d)).toEqual({});
    expect(approvalDraftEdited(fields, d)).toBe(false);
  });

  it('sets changed values, nulls cleared ones and applies ad-hoc rows', () => {
    const d = { wake: { wake_at: '', other_at: '2026-12-25' }, adhoc: [{ key: 'note', value: '' }, { key: 'owner', value: 'kaz' }, { key: '', value: '' }] };
    expect(buildApprovalPatch(fields, d)).toEqual({ wake_at: null, other_at: '2026-12-25', note: null, owner: 'kaz' });
    expect(approvalDraftEdited(fields, d)).toBe(true);
  });

  it('validates wake times', () => {
    expect(wakeValueError('', false)).toBe('');
    expect(wakeValueError('2026-12-24T09:00:00Z', false)).toBe('');
    expect(wakeValueError('2026-12-24T09:00:00+01:00', false)).toBe('');
    expect(wakeValueError('2026-12-24', false)).not.toBe('');
    expect(wakeValueError('2026-12-24', true)).toBe('');
    expect(wakeValueError('tomorrow', true)).not.toBe('');
  });
});

describe('gateWakeFields', () => {
  const t = {
    steps: [
      { id: 'g', key: 'g', name: 'Gate', type: 'gate', position: 0, approval: { mode: 'any', required_approvers: 1, approver_role_id: 'r', rejection_step_id: 'back' } },
      { id: 'wait', key: 'wait', name: 'Waiting', type: 'task', position: 1, timed_wake: { at_field: 'wake_at', default_time_utc: '09:00' } },
      { id: 'back', key: 'back', name: 'Back', type: 'task', position: 2, timed_wake: { at_field: 'retry_at' } },
      { id: 'alt', key: 'alt', name: 'Alt', type: 'task', position: 3, timed_wake: { at_field: 'wake_at' } },
    ],
    transitions: [
      { id: 't1', from_step_id: 'g', to_step_id: 'wait' },
      { id: 't2', from_step_id: 'g', to_step_id: 'back' },
      { id: 't3', from_step_id: 'g', to_step_id: 'alt' },
    ],
  } as unknown as Template;

  it('lists approve-target wake fields once, skipping the rejection step', () => {
    const got = gateWakeFields(t, 'g');
    expect(got.map((f) => [f.at_field, f.step.id, f.allowsDate])).toEqual([['wake_at', 'wait', true]]);
  });
});

describe('schedules', () => {
  const base: Schedule = { id: 's', name: 'n', agent_id: 'a', enabled: true, created_at: '', updated_at: '' };
  it('derives status', () => {
    expect(scheduleStatus({ ...base, run_at: 'x', next_run_at: 'x' })).toBe('armed');
    expect(scheduleStatus({ ...base, run_at: 'x', last_fired_at: 'y' })).toBe('fired');
    expect(scheduleStatus({ ...base, enabled: false, cron_expr: '* * * * *' })).toBe('disabled');
  });
  it('recognises step-managed wakes', () => {
    expect(isTimedWake({ ...base, labels: { 'flow.managed': 'timed_wake' } })).toBe(true);
    expect(isTimedWake(base)).toBe(false);
  });
});
