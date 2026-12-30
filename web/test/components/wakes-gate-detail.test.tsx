// SPDX-License-Identifier: Apache-2.0
// Scheduled wakes and inline gate approval fields on the work item detail view.
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { WorkItemDetail } from '../../src/components/work-item-detail';
import { BUSY_ATTR, BusyContext, createBusyTracker } from '../../src/lib/busy';
import { click, input, instance, mockFetch, tick, workItem } from '../helpers';

const gateTemplate = {
  id: 'tpl_1',
  name: 'Ops',
  description: '',
  version: 1,
  ui_config: null,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  steps: [
    { id: 'stp_review', template_id: 'tpl_1', key: 'review', name: 'Review', type: 'gate', position: 0, approval: { mode: 'any', required_approvers: 1, approver_role_id: 'r', rejection_step_id: 'stp_fix' } },
    { id: 'stp_wait', template_id: 'tpl_1', key: 'wait', name: 'Waiting', type: 'task', position: 1, timed_wake: { at_field: 'wake_at', default_time_utc: '09:00' } },
    { id: 'stp_fix', template_id: 'tpl_1', key: 'fix', name: 'Fix', type: 'task', position: 2 },
  ],
  transitions: [
    { id: 'trn_ok', template_id: 'tpl_1', key: 'ok', name: 'OK', from_step_id: 'stp_review', to_step_id: 'stp_wait' },
    { id: 'trn_no', template_id: 'tpl_1', key: 'no', name: 'No', from_step_id: 'stp_review', to_step_id: 'stp_fix' },
  ],
};

const wake = {
  id: 'sch_1',
  name: 'wake wi_1',
  agent_id: 'agent-ops',
  run_at: '2026-12-24T09:00:00Z',
  next_run_at: '2026-12-24T09:00:00Z',
  enabled: true,
  labels: { 'flow.managed': 'timed_wake' },
  work_item_id: 'wi_1',
  only_in_step_id: 'stp_wait',
  created_at: '2026-12-01T00:00:00Z',
  updated_at: '2026-12-01T00:00:00Z',
};

interface Opts {
  schedules?: unknown[];
  scheduleStatus?: number;
  deleteStatus?: number;
  fields?: Record<string, unknown>;
}

function routes(o: Opts = {}) {
  let current: Record<string, unknown> = workItem({ current_step_id: 'stp_review', fields: o.fields ?? { wake_at: '2026-12-20T09:00:00Z', other: 'y' } });
  let schedules = o.schedules ?? [wake];
  return mockFetch((c) => {
    if (c.url === '/v1/items/wi_1' && c.method === 'GET') return { body: current };
    if (c.url === '/v1/instances/ins_1') return { body: instance };
    if (c.url === '/v1/templates/tpl_1') return { body: gateTemplate };
    if (c.url === '/v1/items/wi_1/history' || c.url === '/v1/items/wi_1/links') return { body: [] };
    if (c.url === '/v1/schedules?work_item_id=wi_1') {
      if (o.scheduleStatus) return { status: o.scheduleStatus, body: { detail: 'forbidden' } };
      return { body: { schedules } };
    }
    if (c.url === '/v1/schedules/sch_1' && c.method === 'DELETE') {
      if (o.deleteStatus) return { status: o.deleteStatus, body: { detail: 'cannot cancel' } };
      schedules = schedules.filter((s) => (s as { id: string }).id !== 'sch_1');
      return { status: 204 };
    }
    if (c.url === '/v1/items/wi_1/approve') {
      const patch = ((c.body as { fields_patch?: Record<string, unknown> }).fields_patch ?? {});
      const fields = { ...(current.fields as Record<string, unknown>) };
      for (const [k, v] of Object.entries(patch)) {
        if (v === null) delete fields[k];
        else fields[k] = v;
      }
      current = { ...current, fields, current_step_id: 'stp_wait', updated_at: '2026-01-05T00:00:00Z' };
      return { body: current };
    }
    return undefined;
  });
}

const button = (el: Element, sel: string) => el.querySelector(`void-button${sel}`);
const scheduleGets = (calls: { url: string; method: string }[]) => calls.filter((c) => c.method === 'GET' && c.url.startsWith('/v1/schedules')).length;

afterEach(() => {
  vi.unstubAllGlobals();
  delete window.__WORKFORT_HOUR_CYCLE__;
});

describe('Scheduled wakes', () => {
  it('lists bound schedules with status, next fire, target and step', async () => {
    window.__WORKFORT_HOUR_CYCLE__ = 'h23';
    routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    const row = el.querySelector('[data-schedule="sch_1"]')!;
    expect(row).not.toBeNull();
    expect(row.textContent).toContain('wake wi_1');
    expect(row.querySelector('[data-cue="timed-wake"]')).not.toBeNull();
    expect(row.querySelector('[data-testid="schedule-status"]')!.textContent).toBe('Armed');
    expect(row.querySelector('[data-cue="only-in-step"]')!.textContent).toContain('Waiting');
    expect(row.querySelector('[data-testid="schedule-target"]')!.textContent).toContain('agent-ops');
    const t = row.querySelector('[data-testid="schedule-next"] time')!;
    expect(t.getAttribute('title')).toBe('2026-12-24T09:00:00Z');
    expect(t.textContent).not.toMatch(/AM|PM/);
  });

  it('shows fired and disabled states and webhook targets', async () => {
    routes({
      schedules: [
        { ...wake, id: 'sch_f', next_run_at: undefined, last_fired_at: '2026-12-24T09:00:01Z', labels: undefined, only_in_step_id: undefined },
        { ...wake, id: 'sch_d', enabled: false, next_run_at: undefined, agent_id: '', target: 'https://hooks.example.test/x' },
      ],
    });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    const fired = el.querySelector('[data-schedule="sch_f"]')!;
    expect(fired.querySelector('[data-testid="schedule-status"]')!.textContent).toBe('Fired');
    expect(fired.querySelector('[data-testid="schedule-fired"] time')!.getAttribute('title')).toBe('2026-12-24T09:00:01Z');
    expect(fired.querySelector('[data-cue="timed-wake"]')).toBeNull();
    const dis = el.querySelector('[data-schedule="sch_d"]')!;
    expect(dis.querySelector('[data-testid="schedule-status"]')!.textContent).toBe('Disabled');
    expect(dis.querySelector('[data-testid="schedule-target"]')!.textContent).toContain('https://hooks.example.test/x');
  });

  it('cancels a schedule via DELETE and removes the row', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="cancel-schedule"]'));
    expect(button(el, '[data-action="cancel-schedule"]')!.hasAttribute('disabled')).toBe(true);
    await tick();
    expect(calls.some((c) => c.method === 'DELETE' && c.url === '/v1/schedules/sch_1')).toBe(true);
    expect(el.querySelector('[data-schedule="sch_1"]')).toBeNull();
  });

  it('shows a delete error and keeps the row', async () => {
    routes({ deleteStatus: 403 });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="cancel-schedule"]'));
    await tick();
    expect(el.querySelector('[data-testid="scheduled-wakes"]')!.textContent).toContain('cannot cancel');
    expect(el.querySelector('[data-schedule="sch_1"]')).not.toBeNull();
  });

  it('hides the section on 403 and keeps the detail view working', async () => {
    routes({ scheduleStatus: 403 });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-testid="scheduled-wakes"]')).toBeNull();
    expect(el.querySelector('[data-testid="current-step"]')!.textContent).toBe('Review');
  });

  it('reports other load errors inline', async () => {
    routes({ scheduleStatus: 500 });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-testid="schedules-error"]')).not.toBeNull();
    expect(el.querySelector('[data-testid="current-step"]')).not.toBeNull();
  });

  it('surfaces errors when a later refetch fails', async () => {
    let fail = false;
    let current: Record<string, unknown> = workItem({ current_step_id: 'stp_review', fields: {} });
    mockFetch((c) => {
      if (c.url === '/v1/items/wi_1' && c.method === 'GET') return { body: current };
      if (c.url === '/v1/instances/ins_1') return { body: instance };
      if (c.url === '/v1/templates/tpl_1') return { body: gateTemplate };
      if (c.url === '/v1/items/wi_1/history' || c.url === '/v1/items/wi_1/links') return { body: [] };
      if (c.url === '/v1/schedules?work_item_id=wi_1') return fail ? { status: 500, body: { detail: 'scheduler down' } } : { body: { schedules: [wake] } };
      if (c.url === '/v1/items/wi_1/approve') {
        fail = true;
        current = { ...current, current_step_id: 'stp_wait', updated_at: '2026-01-05T00:00:00Z' };
        return { body: current };
      }
      return undefined;
    });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-schedule="sch_1"]')).not.toBeNull();
    expect(el.querySelector('[data-testid="schedules-error"]')).toBeNull();
    click(button(el, '[data-action="approve"]'));
    click(button(el, '[data-action="confirm-move"]'));
    await tick();
    expect(el.querySelector('[data-testid="schedules-error"]')!.textContent).toContain('scheduler down');
  });
});

describe('Gate approval fields', () => {
  it('asks for approval fields only once Approve is chosen, and sends no fields_patch when nothing was edited', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-testid="approval-fields"], [data-action="comment"]')).toBeNull();
    click(button(el, '[data-action="approve"]'));
    const wakeInput = el.querySelector('void-input[name="approval-wake_at"]');
    expect(wakeInput!.getAttribute('value')).toBe('2026-12-20T09:00:00Z');
    expect(el.querySelector('[data-wake-field="wake_at"] > void-field-helper')!.textContent).toContain('YYYY-MM-DD');
    const before = scheduleGets(calls);
    click(button(el, '[data-action="confirm-move"]'));
    await tick();
    const approve = calls.find((c) => c.url === '/v1/items/wi_1/approve')!;
    expect(approve.body).toEqual({});
    expect(scheduleGets(calls)).toBeGreaterThan(before);
  });

  it('submits edited and cleared wake fields and ad-hoc fields atomically', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="approve"]'));
    input(el.querySelector('void-input[name="approval-wake_at"]'), '2026-12-24');
    click(button(el, '[data-action="add-approval-field"]'));
    const row = el.querySelector('[data-adhoc-row="0"]')!;
    input(row.querySelector('void-input[name="approval-field-name"]'), 'owner');
    input(row.querySelector('void-input[name="approval-field-value"]'), 'kaz');
    click(button(el, '[data-action="add-approval-field"]'));
    input(el.querySelector('[data-adhoc-row="1"] void-input[name="approval-field-name"]'), 'other');
    input(el.querySelector('void-input[data-action="comment"]'), 'lgtm');
    click(button(el, '[data-action="confirm-move"]'));
    await tick();
    const approve = calls.find((c) => c.url === '/v1/items/wi_1/approve')!;
    expect(approve.body).toEqual({ comment: 'lgtm', fields_patch: { wake_at: '2026-12-24', owner: 'kaz', other: null } });
    // Draft cleared: the item moved past the gate.
    expect(el.querySelector('[data-testid="approval-fields"]')).toBeNull();
  });

  it('emits null when a previously set wake time is cleared', async () => {
    const calls = routes();
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="approve"]'));
    input(el.querySelector('void-input[name="approval-wake_at"]'), '');
    click(button(el, '[data-action="confirm-move"]'));
    await tick();
    expect(calls.find((c) => c.url === '/v1/items/wi_1/approve')!.body).toEqual({ fields_patch: { wake_at: null } });
  });

  it('blocks approval on an invalid wake time', async () => {
    routes({ fields: {} });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    click(button(el, '[data-action="approve"]'));
    input(el.querySelector('void-input[name="approval-wake_at"]'), 'tomorrow');
    expect(button(el, '[data-action="confirm-move"]')!.hasAttribute('disabled')).toBe(true);
    expect(el.querySelector('[data-wake-field="wake_at"]')!.getAttribute('error')).toBeTruthy();
    input(el.querySelector('void-input[name="approval-wake_at"]'), '2026-12-24T10:00:00Z');
    expect(button(el, '[data-action="confirm-move"]')!.hasAttribute('disabled')).toBe(false);
    expect(el.querySelector('[data-wake-field="wake_at"]')!.hasAttribute('error')).toBe(false);
  });

  it('holds the shell busy flag while inline approval edits are present', async () => {
    routes();
    const host = document.createElement('div');
    const tracker = createBusyTracker(host);
    render(
      () => (
        <BusyContext value={tracker}>
          <WorkItemDetail itemId="wi_1" onBack={() => {}} />
        </BusyContext>
      ),
      host
    );
    await tick();
    expect(host.hasAttribute(BUSY_ATTR)).toBe(false);
    click(button(host, '[data-action="approve"]'));
    expect(host.hasAttribute(BUSY_ATTR)).toBe(false);
    const wakeInput = host.querySelector('void-input[name="approval-wake_at"]');
    input(wakeInput, '2026-12-25');
    await tick();
    expect(host.getAttribute(BUSY_ATTR)).toBe('true');
    input(wakeInput, '2026-12-20T09:00:00Z');
    await tick();
    expect(host.hasAttribute(BUSY_ATTR)).toBe(false);
    click(button(host, '[data-action="add-approval-field"]'));
    await tick();
    expect(host.getAttribute(BUSY_ATTR)).toBe('true');
    click(host.querySelector('[data-adhoc-row="0"] [data-action="remove-approval-field"]'));
    await tick();
    expect(host.hasAttribute(BUSY_ATTR)).toBe(false);
  });

  it('shows approval fields when the template resolves after the item on a gate without timed wakes', async () => {
    const plainGate = {
      ...gateTemplate,
      steps: gateTemplate.steps.map((st) => (st.id === 'stp_wait' ? { ...st, timed_wake: undefined } : st)),
    };
    let releaseTemplate: () => void = () => {};
    const templateReady = new Promise<void>((r) => (releaseTemplate = r));
    const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async (url: string) => {
        if (url === '/v1/items/wi_1') return json(workItem({ current_step_id: 'stp_review' }));
        if (url === '/v1/instances/ins_1') return json(instance);
        if (url === '/v1/templates/tpl_1') {
          await templateReady;
          return json(plainGate);
        }
        if (url.startsWith('/v1/schedules')) return json({ schedules: [] });
        if (url.startsWith('/v1/items/wi_1/')) return json([]);
        return new Response(JSON.stringify({ detail: 'not found' }), { status: 404 });
      })
    );
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-testid="approval-fields"]')).toBeNull();
    releaseTemplate();
    await tick();
    click(button(el, '[data-action="approve"]'));
    expect(el.querySelector('[data-testid="approval-fields"]')).not.toBeNull();
    expect(el.querySelector('[data-wake-field]')).toBeNull();
    expect(button(el, '[data-action="add-approval-field"]')).not.toBeNull();
  });

  it('does not show approval fields on task steps', async () => {
    mockFetch((c) => {
      if (c.url === '/v1/items/wi_1') return { body: workItem({ current_step_id: 'stp_wait' }) };
      if (c.url === '/v1/instances/ins_1') return { body: instance };
      if (c.url === '/v1/templates/tpl_1') return { body: gateTemplate };
      if (c.url.startsWith('/v1/schedules')) return { body: { schedules: [] } };
      if (c.url.startsWith('/v1/items/wi_1/')) return { body: [] };
      return undefined;
    });
    const el = document.createElement('div');
    render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
    await tick();
    expect(el.querySelector('[data-testid="approval-fields"]')).toBeNull();
    expect(el.querySelector('[data-testid="scheduled-wakes"]')).toBeNull();
  });
});
