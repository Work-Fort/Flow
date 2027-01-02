// SPDX-License-Identifier: Apache-2.0
import { render } from '@solidjs/web';
import { createSignal, flush } from 'solid-js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QuickView } from '../../src/components/quick-view';
import { NARROW, QUICK_VIEW_CSS } from '../../src/components/quick-view-styles';
import { hasUnsentDrafts, resetDrafts } from '../../src/lib/item-drafts';
import { click, input, mockFetch, tick, type Call } from '../helpers';

const step = (id: string, name: string, position: number, type = 'task') => ({ id, template_id: 'tpl_q', key: id.slice(4), name, type, position });
const move = (id: string, name: string, from: string, to: string) => ({ id, template_id: 'tpl_q', key: id.slice(4), name, from_step_id: from, to_step_id: to });

const template = {
  id: 'tpl_q',
  name: 'sdlc',
  description: '',
  version: 1,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  steps: [
    step('stp_triage', 'Triage', 0),
    step('stp_dev', 'In progress', 1),
    step('stp_review', 'Review', 2, 'gate'),
    step('stp_done', 'Done', 3),
    step('stp_closed', 'Closed', 4),
    step('stp_stuck', 'Stuck', 5),
    step('stp_ha_blocked', 'Blocked', 6),
    step('stp_ha_open', 'Open', 7),
    step('stp_ha_done', 'Done', 8),
  ],
  transitions: [
    move('trn_back', 'Return to triage', 'stp_dev', 'stp_triage'),
    move('trn_ready', 'Ready for review', 'stp_dev', 'stp_review'),
    move('trn_close', 'Close Without Publishing', 'stp_dev', 'stp_closed'),
    move('trn_cancel', 'Cancel', 'stp_dev', 'stp_closed'),
    move('trn_done', 'Finish', 'stp_review', 'stp_done'),
    move('trn_retry', 'Send back', 'stp_stuck', 'stp_dev'),
    move('trn_drop', 'Close Without Publishing', 'stp_stuck', 'stp_closed'),
    move('trn_ha_block', 'Block', 'stp_ha_open', 'stp_ha_blocked'),
    move('trn_ha_complete', 'Complete', 'stp_ha_open', 'stp_ha_done'),
  ],
  integration_hooks: [
    { id: 'hk_1', transition_id: 'trn_close', action: 'close_without_publishing' },
    { id: 'hk_2', transition_id: 'trn_drop', action: 'close_without_publishing' },
    { id: 'hk_3', transition_id: 'trn_ha_block', action: 'require_reason' },
  ],
};

const directory = {
  available: true,
  principals: [
    { kind: 'user', principal: 'sub-kaz', username: 'kaz', display_name: 'Kaz Walker', enabled: true },
    { kind: 'agent', principal: 'agt_dev', username: 'flow-dev', display_name: 'Flow Dev', enabled: true },
  ],
};

function item(over: Record<string, unknown> = {}) {
  return {
    id: 'wi_1',
    instance_id: 'ins_q',
    title: 'Rotate the key',
    description: 'Ask @flow-dev about the staging key.',
    current_step_id: 'stp_dev',
    assigned_agent_id: 'sub-kaz',
    priority: 'high',
    fields: {
      instructions: 'Use the vault.',
      requester: 'agt_dev',
      due_at: '2026-12-24T09:00:00Z',
      action_urls: [{ label: 'Runbook', url: 'https://example.com/runbook' }, { label: 'Evil', url: 'javascript:alert(1)' }, { label: 'Plan', url: 'https://example.com/plan' }],
      ticket: 'OPS-7',
    },
    created_at: '2026-12-17T00:00:00Z',
    updated_at: '2026-12-18T10:00:00Z',
    ...over,
  };
}

const comment = (n: number, over: Record<string, unknown> = {}) => ({
  id: `cmt_${n}`,
  work_item_id: 'wi_1',
  author_principal: 'sub-kaz',
  body: `message ${n}`,
  attachment_ids: [],
  kind: 'comment',
  created_at: new Date(Date.UTC(2026, 11, 18, 10, n)).toISOString(),
  deleted: false,
  ...over,
});

interface Opts {
  item?: ReturnType<typeof item>;
  comments?: ReturnType<typeof comment>[];
  history?: unknown[];
  approvals?: unknown[];
  attachments?: unknown[];
  gate?: () => unknown;
  /** `ui_config` of the template and the instance. */
  ui?: unknown;
  instanceUI?: unknown;
  /** The template cannot be read. */
  noTemplate?: boolean;
  /** Answers a move instead of making it. */
  refuse?: (c: Call) => { status: number; body: unknown } | undefined;
}

function routes(opts: Opts = {}) {
  let current = opts.item ?? item();
  return mockFetch((c) => {
    const path = c.url.split('?')[0].replace(/^\/v1\//, '');
    if (path === 'instances/ins_q') return { body: { id: 'ins_q', template_id: 'tpl_q', project_id: 'prj_1', name: 'Flow development', status: 'active', ui_config: opts.instanceUI } };
    if (path === 'templates/tpl_q') return opts.noTemplate ? { status: 403, body: { detail: 'no' } } : { body: { ...template, ui_config: opts.ui } };
    const m = path.match(/^items\/(wi_\d)(?:\/(.+))?$/);
    if (!m) return undefined;
    if (!m[2]) {
      if (c.method === 'PATCH') {
        const b = c.body as { fields_patch?: object; assigned_agent_id?: string };
        current = { ...current, assigned_agent_id: b.assigned_agent_id ?? current.assigned_agent_id, fields: { ...current.fields, ...b.fields_patch }, updated_at: '2026-12-19T00:00:00Z' };
      }
      return { body: { ...current, id: m[1] } };
    }
    if (m[2] === 'comments') return { body: opts.comments ?? [] };
    if (m[2] === 'history') return { body: opts.history ?? [] };
    if (m[2] === 'approvals') return { body: opts.approvals ?? [] };
    if (m[2] === 'attachments') return { body: opts.attachments ?? [] };
    if (m[2] === 'gate') return opts.gate ? { body: opts.gate() } : undefined;
    const refused = opts.refuse?.(c);
    if (refused) return refused;
    const to = { transition: template.transitions.find((t) => t.id === (c.body as { transition_id?: string })?.transition_id)?.to_step_id, approve: 'stp_done', reject: 'stp_dev' }[m[2]];
    if (!to) return undefined;
    current = { ...current, current_step_id: to, updated_at: '2026-12-19T01:00:00Z' };
    return { body: current };
  });
}

let el: HTMLElement;
let dispose: (() => void) | undefined;
let open: (id: string | null) => void;
let opened: string[];
let closes: number;
let changed: number;

async function mount(id: string | null = 'wi_1') {
  opened = [];
  closes = 0;
  changed = 0;
  el = document.createElement('div');
  document.body.append(el);
  dispose = render(() => {
    const [shown, setShown] = createSignal<string | null>(id);
    open = (next) => {
      setShown(next);
      flush();
    };
    return (
      <QuickView
        itemId={shown()}
        directory={directory as never}
        detailHref={(i) => `/flow/work-items/${i}`}
        onOpenDetail={(i) => opened.push(i)}
        onClose={() => {
          closes++;
          setShown(null);
        }}
        onChanged={() => changed++}
      />
    );
  }, el);
  await tick();
}

function unmount() {
  dispose?.();
  dispose = undefined;
  el?.remove();
}

const q = (sel: string) => el.querySelector<HTMLElement>(sel);
const all = (sel: string) => Array.from(el.querySelectorAll<HTMLElement>(sel));
/** The buttons of the header that are not in its menu. */
const moves = () =>
  all('[data-testid="quick-view-moves"] > void-button').map((b) => ({ label: b.textContent!.trim(), variant: b.getAttribute('variant'), color: b.getAttribute('color') }));
const menu = () => all('[data-testid="quick-view-moves"] void-dropdown-menu-item').map((i) => i.textContent!.trim());
const item1 = (label: string) => all('[data-testid="quick-view-moves"] void-dropdown-menu-item').find((i) => i.textContent!.trim() === label);
const posted = (calls: Call[], action: string) => calls.filter((c) => c.method === 'POST' && c.url === `/v1/items/wi_1/${action}`).map((c) => c.body);

function phone() {
  vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === NARROW, addEventListener() {}, removeEventListener() {} }));
}

beforeEach(() => {
  localStorage.clear();
  resetDrafts();
});

afterEach(() => {
  unmount();
  vi.unstubAllGlobals();
});

describe('quick view window', () => {
  it('is a centered dialog with room around it, and fills a phone', async () => {
    routes();
    await mount();
    const dialog = q('void-dialog[data-quick-view]')!;
    expect(dialog.hasAttribute('open')).toBe(true);
    expect(q('void-drawer')).toBeNull();
    expect(QUICK_VIEW_CSS).toContain('inline-size: min(1280px, calc(100vw - 48px))');
    expect(QUICK_VIEW_CSS).toContain('block-size: min(808px, calc(100dvh - 48px))');
    expect(QUICK_VIEW_CSS.split(`@media ${NARROW}`)[1]).toMatch(/inline-size: 100vw;[\s\S]*block-size: 100dvh;/);
  });

  it('takes the focus itself, not its Close button', async () => {
    routes();
    await mount();
    expect(all('[autofocus]')).toEqual([q('.flow-qv-window')]);
    expect(q('.flow-qv-window')!.getAttribute('tabindex')).toBe('-1');
    expect(q('.flow-qv-window')!.contains(q('void-dialog-title'))).toBe(true);
  });

  it('closes from its button and with Escape', async () => {
    routes();
    await mount();
    click(q('[data-action="close"]'));
    expect(closes).toBe(1);
    expect(q('void-dialog[data-quick-view]')!.hasAttribute('open')).toBe(false);
    open('wi_1');
    await tick();
    q('void-dialog[data-quick-view]')!.dispatchEvent(new CustomEvent('void-close', { detail: { reason: 'escape' }, cancelable: true }));
    flush();
    expect(closes).toBe(2);
  });

  it('heads the window with the title, workflow, step and a priority that stands out', async () => {
    routes();
    await mount();
    expect(q('void-dialog-title')!.textContent).toBe('Rotate the key');
    expect(q('void-dialog-description [data-item-id]')!.textContent).toBe('wi_1');
    expect(q('void-dialog-description')!.textContent).toContain(' · Flow development');
    expect(q('[data-testid="quick-view-step"]')!.textContent).toBe('In progress');
    expect(q('.flow-qv-state [data-priority]')!.textContent).toBe('High');
    const full = q('void-button > a[data-action="open-detail"]')!;
    expect(full.getAttribute('href')).toBe('/flow/work-items/wi_1');
    click(full);
    expect(opened).toEqual(['wi_1']);
    unmount();

    routes({ item: item({ priority: 'normal' }) });
    await mount();
    expect(q('.flow-qv-state [data-priority]')).toBeNull();
  });
});

describe('quick view focus', () => {
  // WebKitGTK can crash when a focused text field is hidden or removed (WebKit #279313).
  // The components are not registered here, so each test puts in the field they render.
  /** Focuses a text field in `host`; tells how things stood when it was blurred. */
  function field(host: Element | null) {
    const text = document.createElement('textarea');
    text.value = '★ unsent';
    host!.append(text);
    text.focus();
    expect(document.activeElement).toBe(text);
    const blurs: { connected: boolean; open: boolean }[] = [];
    text.addEventListener('blur', () => blurs.push({ connected: text.isConnected, open: !!text.closest('void-drawer, void-dialog')?.hasAttribute('open') }));
    return blurs;
  }
  const inTime = [{ connected: true, open: true }];

  for (const name of ['comment', 'response']) {
    const host = () => q(name === 'comment' ? 'void-compose-input[name="comment"]' : 'void-textarea[name="response"]');

    it(`leaves the ${name} field before it closes from its button or with Escape`, async () => {
      routes();
      await mount();
      let blurs = field(host());
      click(q('[data-action="close"]'));
      expect(closes).toBe(1);
      expect(blurs).toEqual(inTime);

      open('wi_1');
      await tick();
      blurs = field(host());
      q('void-dialog[data-quick-view]')!.dispatchEvent(new CustomEvent('void-close', { detail: { reason: 'escape' }, cancelable: true }));
      flush();
      expect(closes).toBe(2);
      expect(blurs).toEqual(inTime);
    });

    it(`leaves the ${name} field before the page removes it`, async () => {
      routes();
      await mount();
      // Another item, as with the Back button.
      let blurs = field(host());
      open('wi_2');
      expect(blurs.map((b) => b.connected)).toEqual([true]);
      await tick();
      blurs = field(host());
      open(null);
      expect(blurs.map((b) => b.connected)).toEqual([true]);
      open('wi_1');
      await tick();
      blurs = field(host());
      dispose!();
      expect(blurs.map((b) => b.connected)).toEqual([true]);
    });
  }

  it('leaves the message field before the discussion is hidden', async () => {
    routes();
    await mount();
    const blurs = field(q('void-compose-input'));
    click(q('[data-action="toggle-discussion"]'));
    expect(q('void-compose-input')).toBeNull();
    expect(blurs).toEqual(inTime);
  });

  it('leaves the message field before the phone drawer closes', async () => {
    phone();
    routes();
    await mount();
    const drawer = q('void-drawer[data-drawer="discussion"]')!;
    for (const shut of [() => click(q('[data-action="close-discussion"]')), () => (drawer.dispatchEvent(new CustomEvent('void-close', { cancelable: true })), flush())]) {
      click(q('[data-action="open-discussion"]'));
      const blurs = field(drawer.querySelector('void-compose-input'));
      shut();
      expect(drawer.hasAttribute('open')).toBe(false);
      expect(blurs).toEqual(inTime);
    }
  });

  it('leaves the reason field before it goes away', async () => {
    routes();
    await mount();
    click(item1('Close Without Publishing')!);
    item1('Close Without Publishing')?.dispatchEvent(new CustomEvent('void-select'));
    flush();
    const blurs = field(q('void-input[name="reason"]'));
    click(q('[data-action="cancel-move"]'));
    expect(q('[data-testid="reason-box"]')).toBeNull();
    expect(blurs).toEqual(inTime);
  });

  it('keeps the focus while a move is under way, and leaves a focus elsewhere alone', async () => {
    routes();
    await mount();
    const outside = document.createElement('input');
    el.append(outside);
    outside.focus();
    click(q('[data-action="close"]'));
    expect(document.activeElement).toBe(outside);

    open('wi_1');
    await tick();
    vi.stubGlobal('fetch', () => new Promise(() => {}));
    click(q('[data-transition="trn_ready"]'));
    const blurs = field(q('void-compose-input'));
    const close = new CustomEvent('void-close', { cancelable: true });
    q('void-dialog[data-quick-view]')!.dispatchEvent(close);
    expect(close.defaultPrevented).toBe(true);
    expect(blurs).toEqual([]);
  });
});

describe('quick view moves', () => {
  it('shows two buttons and a menu, with only the forward move green', async () => {
    routes();
    await mount();
    expect(moves()).toEqual([
      { label: 'Return to triage', variant: 'outline', color: null },
      { label: 'Ready for review', variant: 'filled', color: null },
    ]);
    expect(menu()).toEqual(['Close Without Publishing', 'Cancel']);
  });

  it('has no green button where no move goes forward', async () => {
    routes({ item: item({ current_step_id: 'stp_stuck' }) });
    await mount();
    expect(moves()).toEqual([
      { label: 'Send back', variant: 'outline', color: null },
      { label: 'Close Without Publishing', variant: 'outline', color: null },
    ]);
  });

  it('asks in a small window what a blocked item waits for', async () => {
    let refused = true;
    const calls = routes({ item: item({ current_step_id: 'stp_ha_open' }), refuse: (c) => (c.url.endsWith('/transition') && refused ? { status: 422, body: { detail: 'not now' } } : undefined) });
    mount();
    await tick();
    const button = () => q('[data-transition="trn_ha_block"]')!;
    const dialog = () => q('[data-block-dialog]')!;
    expect(button().textContent!.trim()).toBe('Block…');
    expect(button().getAttribute('variant')).toBe('outline');
    expect(button().hasAttribute('color')).toBe(false);
    expect(q('[data-transition="trn_ha_complete"]')!.getAttribute('variant')).toBe('filled');
    expect(dialog().hasAttribute('open')).toBe(false);

    click(button());
    await tick();
    expect(dialog().hasAttribute('open')).toBe(true);
    expect(q('[data-testid="reason-box"]')).toBeNull();
    expect(dialog().querySelector('void-field')!.getAttribute('label')).toBe('What are you waiting for?');
    expect([...dialog().querySelectorAll('void-button')].map((b) => b.textContent!.trim())).toEqual(['Cancel', 'Block']);
    const confirm = () => dialog().querySelector<HTMLElement>('[data-action="confirm-block"]')!;
    const field = () => dialog().querySelector<HTMLElement>('void-input')!;
    expect(confirm().getAttribute('variant')).toBe('filled');
    // Nothing is sent without a reason.
    input(field(), '   ');
    await tick();
    expect(confirm().hasAttribute('disabled')).toBe(true);
    field().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter' }));
    await tick();
    expect(posted(calls, 'transition')).toEqual([]);

    // A refusal keeps the window and what was written.
    input(field(), ' The webhook URL ');
    await tick();
    click(confirm());
    await tick();
    expect(dialog().textContent).toContain('not now');
    expect(field().getAttribute('value')).toBe(' The webhook URL ');
    refused = false;
    click(confirm());
    await tick();
    expect(posted(calls, 'transition').at(-1)).toEqual({ transition_id: 'trn_ha_block', reason: 'The webhook URL' });
    expect(dialog().hasAttribute('open')).toBe(false);
  });

  it('has Block above Cancel where the buttons are below each other', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === '(max-width: 30rem)', addEventListener() {}, removeEventListener() {} }));
    routes({ item: item({ current_step_id: 'stp_ha_open' }) });
    mount();
    await tick();
    click(q('[data-transition="trn_ha_block"]'));
    await tick();
    expect([...q('[data-block-dialog]')!.querySelectorAll('void-button')].map((b) => b.textContent!.trim())).toEqual(['Block', 'Cancel']);
  });

  it('blocks nothing when its window is cancelled', async () => {
    const calls = routes({ item: item({ current_step_id: 'stp_ha_open' }) });
    mount();
    await tick();
    for (const leave of [
      () => click(q('[data-action="cancel-block"]')),
      () => q('[data-block-dialog]')!.dispatchEvent(new CustomEvent('void-close', { detail: { reason: 'escape' }, cancelable: true })),
    ]) {
      click(q('[data-transition="trn_ha_block"]'));
      await tick();
      input(q('[data-block-dialog] void-input'), 'half');
      leave();
      await tick();
      expect(q('[data-block-dialog]')!.hasAttribute('open')).toBe(false);
      // The quick view itself stays.
      expect(q('void-dialog[data-quick-view]')!.hasAttribute('open')).toBe(true);
    }
    expect(posted(calls, 'transition')).toEqual([]);
    expect(hasUnsentDrafts()).toBe(false);
  });

  it('asks for a needed reason in place, and never disables its button', async () => {
    const calls = routes({ item: item({ current_step_id: 'stp_stuck' }) });
    await mount();
    const drop = q('void-button[data-transition="trn_drop"]')!;
    expect(drop.hasAttribute('disabled')).toBe(false);
    expect(q('[data-testid="reason-box"]')).toBeNull();
    click(drop);
    await tick();
    const box = q('[data-testid="reason-box"]')!;
    expect(box.querySelector('void-field')!.getAttribute('label')).toBe('Why close it without publishing?');
    expect(moves()).toEqual([]);
    expect(Array.from(box.querySelectorAll('void-button')).map((b) => [b.textContent, b.getAttribute('color'), b.hasAttribute('disabled')])).toEqual([
      ['Cancel', null, false],
      ['Close Without Publishing', null, false],
    ]);
    // Nothing is sent without a reason.
    click(q('[data-action="confirm-move"]'));
    await tick();
    expect(posted(calls, 'transition')).toEqual([]);
    click(q('[data-action="cancel-move"]'));
    expect(q('[data-testid="reason-box"]')).toBeNull();
    expect(moves()).toHaveLength(2);

    click(q('void-button[data-transition="trn_drop"]'));
    input(q('void-input[name="reason"]'), ' Not needed ');
    click(q('[data-action="confirm-move"]'));
    await tick();
    expect(posted(calls, 'transition')).toEqual([{ transition_id: 'trn_drop', reason: 'Not needed' }]);
    expect(changed).toBe(1);
    expect(q('[data-testid="reason-box"]')).toBeNull();
    expect(q('[data-testid="quick-view-step"]')!.textContent).toBe('Closed');
  });

  it('opens the same box from the menu, with focus in its field', async () => {
    routes();
    await mount();
    const focus = vi.spyOn(HTMLElement.prototype, 'focus');
    click(item1('Close Without Publishing'));
    await tick(50);
    expect(q('[data-testid="reason-box"]')).not.toBeNull();
    expect(focus.mock.contexts).toContain(q('void-input[name="reason"]'));
    // Cancelling gives focus back to the menu it came from.
    click(q('[data-action="cancel-move"]'));
    await tick(50);
    expect(focus.mock.contexts.at(-1)).toBe(q('[data-testid="quick-view-moves"] [data-action="more"]'));
    focus.mockRestore();
  });

  it('sends the response with a move', async () => {
    const calls = routes();
    await mount();
    input(q('void-textarea[name="response"]'), 'Rotated at 10:00');
    click(q('void-button[data-transition="trn_ready"]'));
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ fields_patch: { response: 'Rotated at 10:00' }, expected_updated_at: '2026-12-18T10:00:00Z' });
    expect(posted(calls, 'transition')).toEqual([{ transition_id: 'trn_ready' }]);
    expect(q('[data-field="response"]')!.textContent).toBe('Rotated at 10:00');
    expect(hasUnsentDrafts()).toBe(false);
  });

  it('keeps what was typed when a move is refused, and says why', async () => {
    routes({ refuse: () => ({ status: 409, body: { detail: 'item moved on' } }) });
    await mount();
    click(item1('Close Without Publishing'));
    input(q('void-input[name="reason"]'), 'Not needed');
    click(q('[data-action="confirm-move"]'));
    await tick();
    expect(q('.flow-qv-head void-banner[color="error"]')!.textContent).toContain('item moved on');
    expect(q('void-input[name="reason"]')!.getAttribute('value')).toBe('Not needed');
    expect(changed).toBe(0);
  });

  it('approves a gate in green and asks why it is rejected', async () => {
    const at = { item: item({ current_step_id: 'stp_review', fields: {} }), gate: () => ({ can_approve: true, can_reject: true }) };
    let calls = routes(at);
    await mount();
    expect(q('[data-testid="quick-view-step"]')!.textContent).toBe('Waiting for your decision');
    expect(moves()).toEqual([
      { label: 'Reject', variant: 'outline', color: null },
      { label: 'Approve', variant: 'filled', color: null },
    ]);
    input(q('void-textarea[name="response"]'), 'Looks good');
    click(q('void-button[data-action="approve"]'));
    await tick();
    expect(posted(calls, 'approve')).toEqual([{ fields_patch: { response: 'Looks good' } }]);
    unmount();

    calls = routes(at);
    await mount();
    click(q('void-button[data-action="reject"]'));
    expect(posted(calls, 'reject')).toEqual([]);
    expect(q('[data-testid="reason-box"] void-field')!.getAttribute('label')).toBe('Why reject it?');
    input(q('void-input[name="reason"]'), 'needs tests');
    click(q('[data-action="confirm-move"]'));
    await tick();
    expect(posted(calls, 'reject')).toEqual([{ comment: 'needs tests' }]);
  });

  it('sends the digest of what it shows, and asks again when that changed', async () => {
    let digest = 'a'.repeat(64);
    const calls = routes({
      item: item({ current_step_id: 'stp_review', fields: {} }),
      gate: () => ({ can_approve: true, subject: { kind: 'release', ref: 'c'.repeat(40), digest, details: [{ key: 'app', label: 'App', value: 'docs' }] } }),
      refuse: (c) => ((c.body as { subject_digest?: string }).subject_digest === digest ? undefined : { status: 409, body: { detail: 'another subject' } }),
    });
    await mount();
    await tick(40);
    expect(q('[data-subject-detail="app"]')!.textContent).toBe('docs');
    const old = digest;
    digest = 'b'.repeat(64);
    click(q('void-button[data-action="approve"]'));
    await tick(60);
    expect(posted(calls, 'approve')).toEqual([{ subject_digest: old }]);
    expect(q('[data-testid="gate-subject-changed"]')).not.toBeNull();
    click(q('void-button[data-action="approve"]'));
    await tick(60);
    expect(posted(calls, 'approve')[1]).toEqual({ subject_digest: digest });
  });

  it('offers no move to someone who may only read', async () => {
    routes({ item: item({ can_write: false, can_comment: false }) });
    await mount();
    expect(moves()).toEqual([]);
    expect(q('void-textarea[name="response"]')).toBeNull();
    expect(q('void-compose-input')).toBeNull();
  });
});

describe('quick view content', () => {
  it('shows the facts, text, fields and links in blocks', async () => {
    routes();
    await mount();
    expect(all('[data-block="facts"] dt').map((d) => d.textContent)).toEqual(['Assignee', 'Asked by', 'Due', 'Link']);
    expect(q('[data-field="requester"]')!.textContent).toBe('Flow Dev');
    expect(q('[data-field="instructions"]')!.textContent).toBe('Use the vault.');
    expect(q('[data-field="description"]')!.textContent).toContain('@flow-dev');
    expect(q('[data-block="fields"]')!.textContent).toContain('OPS-7');
    // The first link is a fact; an unsafe one shows nowhere.
    expect(q('[data-block="facts"] a')!.getAttribute('href')).toBe('https://example.com/runbook');
    expect(all('[data-block="links"] a').map((a) => a.getAttribute('href'))).toEqual(['https://example.com/plan']);
    expect(q('[data-block="links"] a')!.getAttribute('rel')).toBe('noopener noreferrer');
  });

  it('has no technical note under the response, and no underlined links', async () => {
    routes();
    await mount();
    expect(q('void-textarea[name="response"]')).not.toBeNull();
    expect(el.textContent).not.toContain('Saved on the item');
    expect(el.textContent).not.toContain('fields.response');
    expect(QUICK_VIEW_CSS).toMatch(/\.flow-qv :is\(a\[href\], \.flow-qv-link\), \.flow-qv-drawer a\[href\] \{ text-decoration: none; \}/);
    expect(QUICK_VIEW_CSS).not.toContain('underline');
  });

  it('shows the assignee by name alone, and the others with their ID in the list', async () => {
    routes();
    await mount();
    const option = (id: string) => q(`void-option[value="${id}"]`)!;
    expect(option('sub-kaz').getAttribute('label')).toBe('Kaz Walker');
    expect(option('sub-kaz').textContent).toBe('Kaz Walker (@kaz)');
    expect(option('agt_dev').hasAttribute('label')).toBe(false);
    unmount();

    // Assigned by username, which is no option's value.
    routes({ item: item({ assigned_agent_id: 'flow-dev' }) });
    await mount();
    expect(option('flow-dev').getAttribute('label')).toBe('Flow Dev');
  });

  it('shows the files first at an approval step, and after the fields elsewhere', async () => {
    const attachments = [
      { id: 'att_1', work_item_id: 'wi_1', filename: 'window.png', content_type: 'image/png', size_bytes: 2000, source: 'upload', created_at: '2026-12-18T10:00:00Z', url: '/media/att_1' },
    ];
    const blocks = () => all('[data-block]').map((b) => b.dataset.block);
    routes({ attachments });
    await mount();
    expect(blocks()).toEqual(['facts', 'instructions', 'description', 'fields', 'files', 'links', 'response']);
    // Who uploaded it is no news; deleting it is in its menu.
    expect(q('[data-attachment="att_1"] [data-source]')).toBeNull();
    expect(q('[data-attachment="att_1"] void-button[color="error"]')).toBeNull();
    expect(q('[data-attachment="att_1"] void-dropdown-menu-item')!.textContent!.trim()).toBe('Delete');
    unmount();

    routes({ attachments, item: item({ current_step_id: 'stp_review' }), gate: () => ({ can_approve: true, can_reject: true }) });
    await mount();
    expect(blocks()).toEqual(['facts', 'files', 'instructions', 'description', 'fields', 'links', 'response']);
  });

  it('writes field labels as normal text and lets text run to 720px', () => {
    expect(QUICK_VIEW_CSS).toMatch(/\.flow-qv-main dt \{[^}]*text-transform: none;/);
    expect(QUICK_VIEW_CSS).toContain('.flow-qv-block [data-markdown] { --void-measure: 720px; }');
  });

  it('reassigns through the picker', async () => {
    const calls = routes();
    await mount();
    const picker = q('void-combobox[data-assignee-picker]')!;
    expect(picker.getAttribute('value')).toBe('sub-kaz');
    picker.dispatchEvent(new CustomEvent('void-change', { detail: { value: 'agt_dev' } }));
    flush();
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toEqual({ assigned_agent_id: 'agt_dev', expected_updated_at: '2026-12-18T10:00:00Z' });
    expect(changed).toBe(1);
  });
});

describe('quick view content chosen by the workflow', () => {
  const blocks = () => all('[data-block]').map((b) => b.dataset.block);
  const heads = () => all('.flow-qv-block > h3').map((h) => h.textContent);
  const facts = () => all('[data-fact]').map((f) => [f.querySelector('dt')!.textContent, f.querySelector('dd')!.textContent]);
  const file = (n: number, content_type: string) => ({
    id: `att_${n}`, work_item_id: 'wi_1', filename: `file-${n}`, content_type, size_bytes: 2000, source: 'upload', created_at: '2026-12-18T10:00:00Z', url: `/media/att_${n}`,
  });
  const tasks = [{ text: 'Contract signed', done: true, note: 'sub-kaz' }, { text: 'Laptop set up', note: 'Due Monday' }];

  it('shows its facts and blocks in its order, and the rest of the window as always', async () => {
    routes({
      ui: {
        field_hints: { team: { type: 'string', label: 'Group' } },
        quick_view: {
          facts: [{ key: 'starts_on', label: 'Starts' }, 'team', { key: 'guide' }, 'remote'],
          blocks: [
            { type: 'progress', key: 'tasks' },
            { type: 'checklist', key: 'tasks', label: 'Before the first day' },
            { type: 'text', key: 'description', label: 'About' },
            { type: 'text', key: 'missing' },
            'links',
            'pictures',
            'files',
            'response',
          ],
        },
      },
      item: item({ fields: { ...item().fields, starts_on: '2027-01-04', team: 'Support', guide: 'agt_dev', remote: true, tasks } }),
      attachments: [file(1, 'image/png'), file(2, 'application/pdf')],
      comments: [comment(1)],
    });
    await mount();
    expect(facts()).toEqual([['Starts', expect.stringMatching(/^Mon, Jan 4/)], ['Group', 'Support'], ['Guide', 'Flow Dev'], ['Remote', 'Yes']]);
    expect(blocks()).toEqual(['facts', 'progress', 'checklist', 'text', 'links', 'pictures', 'files', 'response']);
    expect(heads()).toEqual(['1 of 2 done', 'Before the first day', 'About', 'Links', 'Pictures', 'Files', 'Response']);
    const bar = q('[data-block="progress"] void-progress')!;
    expect([bar.getAttribute('value'), bar.getAttribute('max')]).toEqual(['1', '2']);
    expect(all('[data-task]').map((t) => [t.dataset.task, t.querySelector('svg')!.getAttribute('aria-label'), t.textContent])).toEqual([
      ['done', 'Done', 'Contract signedKaz Walker'],
      ['open', 'Not done', 'Laptop set upDue Monday'],
    ]);
    // Each file shows once, and no link is left out for want of a fact.
    expect(all('[data-block="pictures"] [data-attachment]').map((a) => a.dataset.attachment)).toEqual(['att_1']);
    expect(all('[data-block="files"] [data-attachment]').map((a) => a.dataset.attachment)).toEqual(['att_2']);
    // A picture has its name and menu below it, not its size.
    expect(q('[data-block="pictures"] void-card')!.getAttribute('padding')).toBe('none');
    expect(q('[data-block="pictures"] void-row-text')!.textContent).toBe('file-1');
    expect(q('[data-block="pictures"] void-dropdown-menu')).not.toBeNull();
    expect(all('[data-block="links"] a').map((a) => a.textContent)).toEqual(['Runbook', 'Plan']);

    expect(q('void-dialog-title')!.textContent).toBe('Rotate the key');
    expect(q('[data-testid="quick-view-step"]')!.textContent).toBe('In progress');
    expect(moves().map((m) => m.label)).toEqual(['Return to triage', 'Ready for review']);
    expect(q('[data-comment="cmt_1"]')).not.toBeNull();
  });

  it('keeps the standard blocks with its own facts, and the standard facts with its own blocks', async () => {
    routes({ ui: { quick_view: { facts: ['assignee', 'ticket'] } } });
    await mount();
    expect(all('[data-fact] dt').map((d) => d.textContent)).toEqual(['Assignee', 'Ticket']);
    expect(blocks()).toEqual(['facts', 'instructions', 'description', 'fields', 'links', 'response']);
    expect(all('[data-block="links"] a')).toHaveLength(2);
    unmount();

    routes({ ui: { quick_view: { blocks: [{ type: 'text', key: 'description' }, 'links'] } } });
    await mount();
    expect(all('[data-fact] dt').map((d) => d.textContent)).toEqual(['Assignee', 'Asked by', 'Due', 'Link']);
    expect(blocks()).toEqual(['facts', 'text', 'links']);
    expect(all('[data-block="links"] a').map((a) => a.textContent)).toEqual(['Plan']);
  });

  it('shows the person it is about above the facts, and nobody without a name', async () => {
    const ui = { quick_view: { person: { name: 'full_name', role: 'job' } } };
    const text = (part: string) => q(`[data-block="person"] [data-person="${part}"]`)?.textContent;
    routes({ ui, item: item({ fields: { full_name: 'Jordan Miles', job: 'Support engineer' } }) });
    await mount();
    expect(blocks().slice(0, 2)).toEqual(['person', 'facts']);
    expect([text('name'), text('role')]).toEqual(['Jordan Miles', 'Support engineer']);
    expect(q('[data-block="person"] void-avatar')!.getAttribute('initials')).toBe('JM');
    unmount();

    routes({ ui, item: item({ fields: { full_name: 'agt_dev' } }) });
    await mount();
    expect([text('name'), text('role')]).toEqual(['Flow Dev', undefined]);
    unmount();

    routes({ ui, item: item({ fields: { job: 'Support engineer' } }) });
    await mount();
    expect(q('[data-block="person"]')).toBeNull();
  });

  it('shows a due day as that day, without a time', async () => {
    routes({ item: item({ fields: { due_at: '2027-01-04' } }) });
    await mount();
    expect(q('[data-field="due_at"]')!.textContent).toMatch(/^Mon, Jan 4(, 2027)?$/);
  });

  it('shows the last minute of a day as the end of that day', async () => {
    routes({ item: item({ fields: { due_at: new Date(2027, 0, 4, 23, 59).toISOString() } }) });
    await mount();
    expect(q('[data-field="due_at"]')!.textContent).toMatch(/^Jan 4(, 2027)?, End of day$/);
  });

  it('prefers the view of the instance over that of the template', async () => {
    routes({ ui: { quick_view: { blocks: ['links'] } }, instanceUI: { quick_view: { blocks: ['response'] } } });
    await mount();
    expect(blocks()).toEqual(['facts', 'response']);
  });

  it('names a percentage, which says little by itself', async () => {
    routes({ ui: { quick_view: { blocks: [{ type: 'progress', key: 'coverage' }] } }, item: item({ fields: { coverage: 40 } }) });
    await mount();
    expect(heads()).toEqual(['Coverage']);
    expect(q('[data-block="progress"]')!.textContent).toContain('40%');
  });

  it('always shows what a gate approves', async () => {
    routes({
      ui: { quick_view: { blocks: [{ type: 'text', key: 'description' }] } },
      item: item({ current_step_id: 'stp_review', fields: {} }),
      gate: () => ({ can_approve: true, subject: { kind: 'release', ref: 'c'.repeat(40), digest: 'a'.repeat(64), details: [{ key: 'app', label: 'App', value: 'docs' }] } }),
    });
    await mount();
    await tick(40);
    expect(blocks()).toEqual(['facts', 'gate-subject', 'text']);
  });

  it('sends the response it was given a name for', async () => {
    const calls = routes({ ui: { quick_view: { blocks: [{ type: 'response', label: 'Your answer' }] } } });
    await mount();
    expect(heads()).toEqual(['Your answer']);
    input(q('void-textarea[name="response"]'), 'Yes');
    click(q('void-button[data-transition="trn_ready"]'));
    await tick();
    expect(calls.find((c) => c.method === 'PATCH')!.body).toMatchObject({ fields_patch: { response: 'Yes' } });
  });

  it('shows the standard view when the workflow cannot be read', async () => {
    routes({ noTemplate: true });
    await mount();
    expect(blocks()).toContain('description');
    expect(q('.flow-qv-main void-skeleton')).toBeNull();
  });
});

describe('quick view drafts', () => {
  it('keeps the response, reason and message of each item while it is closed', async () => {
    routes();
    await mount();
    expect(hasUnsentDrafts()).toBe(false);
    input(q('void-textarea[name="response"]'), 'half an answer');
    input(q('void-compose-input'), 'half a message');
    click(item1('Close Without Publishing'));
    input(q('void-input[name="reason"]'), 'half a reason');
    click(q('[data-action="close"]'));
    await tick();
    expect(q('void-textarea[name="response"]')).toBeNull();
    expect(hasUnsentDrafts()).toBe(true);

    open('wi_2');
    await tick();
    expect(q('void-textarea[name="response"]')!.getAttribute('value') ?? '').toBe('');
    expect(q('void-compose-input')!.getAttribute('value') ?? '').toBe('');
    expect(q('[data-testid="reason-box"]')).toBeNull();

    open('wi_1');
    await tick();
    expect(q('void-textarea[name="response"]')!.getAttribute('value')).toBe('half an answer');
    expect(q('void-compose-input')!.getAttribute('value')).toBe('half a message');
    expect(q('void-input[name="reason"]')!.getAttribute('value')).toBe('half a reason');
  });
});

describe('quick view discussion', () => {
  const messages = () => all('[data-timeline="comment"]').map((m) => m.getAttribute('data-comment'));

  it('shows moves and approvals as lines between the messages, the newest last', async () => {
    routes({
      comments: [comment(1), comment(5)],
      history: [{ id: 'h1', work_item_id: 'wi_1', from_step_id: 'stp_triage', to_step_id: 'stp_dev', triggered_by: 'agt_dev', timestamp: '2026-12-18T10:02:00Z' }],
      approvals: [{ id: 'ap1', work_item_id: 'wi_1', step_id: 'stp_review', agent_id: 'sub-kaz', decision: 'approved', comment: '', timestamp: '2026-12-18T10:03:00Z' }],
    });
    await mount();
    expect(all('[data-timeline-list] > [data-timeline]').map((e) => e.getAttribute('data-timeline'))).toEqual(['comment', 'transition', 'approval', 'comment']);
    expect(q('[data-timeline="transition"]')!.textContent).toContain('Moved to In progress');
    expect(q('[data-timeline="approval"]')!.textContent).toContain('Approved by Kaz Walker');
  });

  it('starts at the newest messages and adds older ones on the way up', async () => {
    routes({ comments: Array.from({ length: 50 }, (_, i) => comment(i + 1)) });
    await mount();
    expect(messages()).toHaveLength(30);
    expect(messages()[0]).toBe('cmt_21');
    expect(messages().at(-1)).toBe('cmt_50');
    const newest = q('[data-comment="cmt_50"]');
    q('.flow-qv-scroll')!.dispatchEvent(new Event('scroll'));
    flush();
    expect(messages()).toHaveLength(50);
    expect(messages()[0]).toBe('cmt_1');
    expect(q('[data-comment="cmt_50"]')).toBe(newest);
  });

  it('collapses, and stays collapsed the next time', async () => {
    routes({ comments: [comment(1)] });
    await mount();
    const toggle = () => q('[data-action="toggle-discussion"]')!;
    expect(toggle().getAttribute('aria-expanded')).toBe('true');
    click(toggle());
    expect(toggle().getAttribute('aria-expanded')).toBe('false');
    expect(q('.flow-qv-discussion')).toBeNull();
    unmount();

    await mount();
    expect(q('.flow-qv-body')!.getAttribute('data-discussion')).toBe('hidden');
    expect(q('.flow-qv-discussion')).toBeNull();
    click(toggle());
    expect(messages()).toEqual(['cmt_1']);
    unmount();

    await mount();
    expect(toggle().getAttribute('aria-expanded')).toBe('true');
  });

  it('opens from a bar at the bottom of a phone, which previews the last message', async () => {
    phone();
    routes({ comments: [comment(1), comment(2, { body: '**Done**, see `main`' }), comment(3, { deleted: true, body: '' })] });
    await mount();
    expect(q('.flow-qv-side')).toBeNull();
    expect(q('[data-last-message]')!.textContent).toBe('Done, see main');
    const drawer = q('void-drawer[data-drawer="discussion"]')!;
    expect(drawer.getAttribute('side')).toBe('bottom');
    expect(drawer.hasAttribute('open')).toBe(false);
    // `hide-close` would also turn off closing with a swipe.
    expect(drawer.hasAttribute('hide-close')).toBe(false);
    click(q('[data-action="open-discussion"]'));
    expect(drawer.hasAttribute('open')).toBe(true);
    expect(messages()).toEqual(['cmt_1', 'cmt_2', 'cmt_3']);
    input(drawer.querySelector('void-compose-input'), 'unsent');
    // Closing the drawer leaves the window open.
    drawer.dispatchEvent(new CustomEvent('void-close', { cancelable: true }));
    flush();
    expect(drawer.hasAttribute('open')).toBe(false);
    expect(closes).toBe(0);
    click(q('[data-action="open-discussion"]'));
    expect(drawer.querySelector('void-compose-input')!.getAttribute('value')).toBe('unsent');
  });

  it('keeps the phone drawer above the keyboard, and stops following it once closed', async () => {
    phone();
    const view = Object.assign(new EventTarget(), { scale: 1, height: window.innerHeight, offsetTop: 0 });
    const add = vi.spyOn(view, 'addEventListener');
    const remove = vi.spyOn(view, 'removeEventListener');
    vi.stubGlobal('visualViewport', view);
    routes();
    await mount();
    const drawer = q('void-drawer[data-drawer="discussion"]')!;
    const covered = () => drawer.style.getPropertyValue('--flow-qv-keyboard');
    expect(covered()).toBe('0px');
    expect(add.mock.calls.map(([type]) => type)).toEqual(['resize', 'scroll']);
    expect(remove).not.toHaveBeenCalled();

    view.height -= 300;
    view.dispatchEvent(new Event('resize'));
    expect(covered()).toBe('300px');

    open(null);
    // The very listeners that were added, or removing them does nothing.
    expect(remove.mock.calls).toEqual(add.mock.calls);
    view.height -= 100;
    view.dispatchEvent(new Event('resize'));
    expect(covered()).toBe('300px');
  });

  it('leaves room for one button beside the menu on a phone', async () => {
    phone();
    routes();
    await mount();
    expect(moves().map((m) => m.label)).toEqual(['Ready for review']);
    expect(menu()).toEqual(['Return to triage', 'Close Without Publishing', 'Cancel']);
  });
});
