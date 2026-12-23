// SPDX-License-Identifier: Apache-2.0
// The approval subject of a gate on the work item detail view.
import { render } from '@solidjs/web';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { WorkItemDetail } from '../../src/components/work-item-detail';
import { click, input, instance, mockFetch, template, tick, workItem } from '../helpers';

const OLD = 'a'.repeat(64);
const NEW = 'b'.repeat(64);
const COMMIT = 'c'.repeat(40);

const subject = (digest: string, app = 'docs-site') => ({
  kind: 'web-bundle-release',
  ref: COMMIT,
  digest,
  details: [
    { key: 'destination', label: 'Destination', value: `prj_1 / ${app}` },
    { key: 'artifact_digest', label: 'Bundle digest', value: 'd'.repeat(64) },
  ],
});

const subjectTemplate = {
  ...template,
  steps: template.steps.map((s) =>
    s.type === 'gate' ? { ...s, approval: { mode: 'any', required_approvers: 1, approver_role_id: '', subject: { kind: 'web-bundle-release' } } } : s
  ),
};

/** What the fake server holds; tests change it while the view is open. */
interface Server {
  gate: { status?: number; body: unknown };
  /** The digest an approval must name; undefined when any is accepted. */
  wants?: string;
  refusal?: string;
  item: Record<string, unknown>;
  template: unknown;
}

function serve(over: Partial<Server> = {}) {
  const server: Server = {
    gate: { body: { can_approve: true, subject: subject(OLD) } },
    wants: OLD,
    item: workItem({ current_step_id: 'stp_review' }),
    template: subjectTemplate,
    ...over,
  };
  const calls = mockFetch((c) => {
    if (c.url === '/v1/items/wi_1/gate') return server.gate;
    if (c.url === '/v1/items/wi_1') return { body: server.item };
    if (c.url === '/v1/instances/ins_1') return { body: instance };
    if (c.url === '/v1/templates/tpl_1') return { body: server.template };
    if (c.url === '/v1/items/wi_1/approve') {
      const sent = (c.body as { subject_digest?: string }).subject_digest;
      if (server.refusal || sent !== server.wants) return { status: 409, body: { detail: server.refusal ?? 'another subject' } };
      server.item = { ...server.item, current_step_id: 'stp_doing', updated_at: '2026-01-05T00:00:00Z' };
      return { body: server.item };
    }
    if (c.url.startsWith('/v1/schedules')) return { body: { schedules: [] } };
    if (c.url.startsWith('/v1/items/wi_1/')) return { body: [] };
    return undefined;
  });
  const approvals = () => calls.filter((c) => c.url === '/v1/items/wi_1/approve').map((c) => c.body);
  return { server, calls, approvals };
}

async function open() {
  const el = document.createElement('div');
  dispose = render(() => <WorkItemDetail itemId="wi_1" onBack={() => {}} />, el);
  await tick(60);
  return el;
}

let dispose: (() => void) | undefined;
const button = (el: Element, action: string) => el.querySelector(`void-button[data-action="${action}"]`);
const text = (el: Element, sel: string) => el.querySelector(sel)?.textContent;
const changed = (el: Element) => el.querySelector('[data-testid="gate-subject-changed"]');

afterEach(() => {
  dispose?.();
  dispose = undefined;
  vi.unstubAllGlobals();
});

describe('Gate approval subject', () => {
  it('shows every field of the subject and sends its digest with the approval', async () => {
    const { approvals } = serve();
    const el = await open();
    expect(text(el, '[data-subject="kind"]')).toBe('web-bundle-release');
    expect(text(el, '[data-subject="ref"]')).toBe(COMMIT);
    expect(text(el, '[data-subject-detail="destination"]')).toBe('prj_1 / docs-site');
    expect(text(el, '[data-subject-detail="artifact_digest"]')).toBe('d'.repeat(64));
    expect(text(el, '[data-subject="digest"]')).toBe(OLD);
    expect(changed(el)).toBeNull();

    click(button(el, 'approve'));
    input(el.querySelector('void-input[data-action="comment"]'), 'checked');
    click(button(el, 'confirm-move'));
    await tick(60);
    expect(approvals()).toEqual([{ comment: 'checked', subject_digest: OLD }]);
    expect(el.querySelector('[data-testid="gate-subject"]')).toBeNull();
  });

  it('reloads a subject that changed (409) and approves it only when asked again', async () => {
    const { server, approvals } = serve();
    const el = await open();
    server.gate = { body: { can_approve: true, subject: subject(NEW, 'shop') } };
    server.wants = NEW;
    click(button(el, 'approve'));
    input(el.querySelector('void-input[data-action="comment"]'), 'checked');
    click(button(el, 'confirm-move'));
    await tick(60);
    expect(approvals()).toEqual([{ comment: 'checked', subject_digest: OLD }]);
    expect(changed(el)).not.toBeNull();
    expect(text(el, '[data-subject="digest"]')).toBe(NEW);
    expect(text(el, '[data-subject-detail="destination"]')).toBe('prj_1 / shop');
    expect(button(el, 'confirm-move')).toBeNull();

    click(button(el, 'approve'));
    click(button(el, 'confirm-move'));
    await tick(60);
    expect(approvals()).toEqual([
      { comment: 'checked', subject_digest: OLD },
      { comment: 'checked', subject_digest: NEW },
    ]);
  });

  it('shows the reason of a 409 when the subject is still the same', async () => {
    const { approvals } = serve({ refusal: 'checks have not passed' });
    const el = await open();
    click(button(el, 'approve'));
    click(button(el, 'confirm-move'));
    await tick(60);
    expect(approvals()).toHaveLength(1);
    expect(changed(el)).toBeNull();
    expect(el.textContent).toContain('checks have not passed');
  });

  it('asks again when the item came back to the gate with another subject while it was open', async () => {
    const { server, approvals } = serve();
    const el = await open();
    click(button(el, 'approve'));
    expect(button(el, 'confirm-move')).not.toBeNull();
    server.gate = { body: { can_approve: true, subject: subject(NEW) } };
    server.item = { ...server.item, updated_at: '2026-01-04T00:00:00Z' };
    window.dispatchEvent(new Event('focus'));
    await tick(60);
    expect(changed(el)).not.toBeNull();
    expect(button(el, 'confirm-move')).toBeNull();
    expect(text(el, '[data-subject="digest"]')).toBe(NEW);
    expect(approvals()).toEqual([]);
  });

  it('does not offer approval when the gate has no valid subject', async () => {
    serve({ gate: { body: { can_reject: true } } });
    const el = await open();
    expect(el.querySelector('[data-testid="gate-subject-missing"]')).not.toBeNull();
    expect(button(el, 'approve')!.hasAttribute('disabled')).toBe(true);
    expect(button(el, 'reject')!.hasAttribute('disabled')).toBe(false);
  });

  it('does not offer approval until a gate that failed to load is read', async () => {
    const { server } = serve({ gate: { status: 500, body: { detail: 'store down' } } });
    const el = await open();
    expect(text(el, '[data-testid="gate-subject-error"]')).toContain('store down');
    expect(button(el, 'approve')!.hasAttribute('disabled')).toBe(true);
    server.gate = { body: { can_approve: true, subject: subject(OLD) } };
    click(button(el, 'reload-gate-subject'));
    await tick(60);
    expect(el.querySelector('[data-testid="gate-subject-error"]')).toBeNull();
    expect(changed(el)).toBeNull();
    expect(button(el, 'approve')!.hasAttribute('disabled')).toBe(false);
  });

  it('shows the subject to someone who may only read the item', async () => {
    serve({ item: workItem({ current_step_id: 'stp_review', can_write: false }) });
    const el = await open();
    expect(text(el, '[data-subject="digest"]')).toBe(OLD);
    expect(button(el, 'approve')).toBeNull();
  });

  it('approves a gate without a subject as before', async () => {
    const { approvals } = serve({ gate: { body: { can_approve: true } }, wants: undefined, template });
    const el = await open();
    expect(el.querySelector('[data-testid="gate-subject"]')).toBeNull();
    click(button(el, 'approve'));
    click(button(el, 'confirm-move'));
    await tick(60);
    expect(approvals()).toEqual([{}]);
  });
});
