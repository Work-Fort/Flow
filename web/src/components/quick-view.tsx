// SPDX-License-Identifier: Apache-2.0
// The quick view of a work item over the queue: what it is about, its
// discussion, and its moves, without leaving the queue. The header with the
// moves stays in view; the middle and the discussion scroll on their own.
import { createMemo, createSignal, For, onCleanup, Show, untrack } from 'solid-js';
import { FlowAPIError } from '../client';
import { adoptStyles } from '../lib/adopt-styles';
import { isBlockMove } from '../lib/blocked-step';
import { useBusy } from '../lib/busy';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { createGateSubject } from '../lib/gate-subject';
import { createItemActivity } from '../lib/item-activity';
import { priorityColor } from '../lib/item-columns';
import { itemDraft } from '../lib/item-drafts';
import { previewText } from '../lib/markdown';
import { createMediaQuery } from '../lib/media-query';
import { releaseFocus, releaseFocusOnCleanup } from '../lib/release-focus';
import { createResource } from '../lib/resource';
import { stepTone, toneColor } from '../lib/step-tone';
import { fetchInstance } from '../stores/instances';
import type { PrincipalDirectory } from '../stores/principals';
import type { SearchEntry } from '../stores/search';
import {
  asksReason,
  fetchTemplate,
  forwardTransition,
  isDestructiveTransition,
  outgoingTransitions,
  reasonQuestion,
  requiresReason,
  stepName,
  type Transition,
} from '../stores/templates';
import { workItemsAPI, type WorkItem } from '../stores/work-items';
import { BlockDialog } from './block-dialog';
import { Discussion } from './discussion';
import { PriorityLabel } from './priority-label';
import { ItemID } from './primitives/item-id';
import { isPlainClick } from './primitives/item-link';
import { OverflowMenu } from './primitives/overflow-menu';
import { QuickViewBlocks, type BlockContext } from './quick-view-blocks';
import { NARROW, QUICK_VIEW_CSS } from './quick-view-styles';

interface Props {
  /** The item shown; the window is open while it is set. */
  itemId: string | null;
  /** Its queue row, shown while the full item loads. */
  entry?: SearchEntry | null;
  directory: PrincipalDirectory | undefined;
  /** URL of the full detail page. */
  detailHref: (id: string) => string;
  onOpenDetail: (id: string) => void;
  onClose: () => void;
  /** After any change (action, assignee): refresh the queue and counts. */
  onChanged: (item: WorkItem) => void;
}

/** A move out of the current step. Only a forward one is green. */
interface Move {
  /** A transition ID, or `approve` or `reject` at a gate. */
  id: string;
  label: string;
  forward: boolean;
  /** Ends or turns down the work: last in the menu. */
  destructive: boolean;
  /** Asked for before the move is made. */
  reason: boolean;
  /** Asks for its reason in a window of its own. */
  blocks?: boolean;
  disabled: boolean;
  transition?: Transition;
  run: () => void;
}

const DISCUSSION_KEY = 'flow.quick-view.discussion';

function discussionHidden(): boolean {
  try {
    return globalThis.localStorage?.getItem(DISCUSSION_KEY) === 'hidden';
  } catch {
    return false;
  }
}

function rememberDiscussion(hidden: boolean) {
  try {
    globalThis.localStorage?.setItem(DISCUSSION_KEY, hidden ? 'hidden' : 'shown');
  } catch {
    /* Storage is off: the choice lasts as long as the page. */
  }
}

const ICON = {
  viewBox: '0 0 24 24',
  width: '18',
  height: '18',
  fill: 'none',
  stroke: 'currentColor',
  'stroke-width': '1.75',
  'stroke-linecap': 'round',
  'stroke-linejoin': 'round',
  'aria-hidden': 'true',
} as const;

const CloseIcon = () => <svg {...ICON}><path d="M5 5l14 14M19 5L5 19" /></svg>;

export function QuickView(props: Props) {
  adoptStyles(QUICK_VIEW_CSS);
  const [busy, setBusy] = createSignal(false);
  // The queue owns open state: keep the window up while an action runs.
  let dialog: HTMLElement | undefined;
  const close = () => {
    if (untrack(busy)) return;
    releaseFocus(dialog);
    props.onClose();
  };
  return (
    <void-dialog
      class="flow-qv"
      open={props.itemId ? true : undefined}
      data-quick-view=""
      ref={[
        (el: HTMLElement) => {
          dialog = el;
        },
        listen('void-close', (e: Event) => {
          if (busy()) {
            e.preventDefault();
            return;
          }
          // Also fired after the queue closed it.
          if (props.itemId) close();
        }),
      ]}
    >
      {/* Keyed: nothing of one item, such as its comments, shows in another's window. */}
      <Show when={props.itemId} keyed>
        {(id) => <ItemWindow {...props} itemId={id} busy={busy()} setBusy={setBusy} close={close} />}
      </Show>
    </void-dialog>
  );
}

interface WindowProps extends Props {
  itemId: string;
  busy: boolean;
  setBusy: (busy: boolean) => void;
  close: () => void;
}

function ItemWindow(props: WindowProps) {
  const id = untrack(() => props.itemId);
  const [item, { mutate: setItem, refetch: refetchItem }] = createResource(() => workItemsAPI.get(id));
  const [instance] = createResource(() => item()?.instance_id, fetchInstance);
  const [template] = createResource(() => instance()?.template_id, fetchTemplate);
  /** The workflow chooses what the middle shows; one that cannot be read gets the standard view. */
  const layoutKnown = () => !!template() || !!instance.error || !!template.error;
  const draft = itemDraft(id);
  const [error, setError] = createSignal('');
  const narrow = createMediaQuery(NARROW);
  const [hidden, setHidden] = createSignal(discussionHidden());
  const [drawer, setDrawer] = createSignal(false);
  let drawerEl: HTMLElement | undefined;
  const closeDrawer = () => {
    releaseFocus(drawerEl);
    setDrawer(false);
  };

  useBusy(() => props.busy);

  const entry = () => (props.entry && props.entry.id === id ? props.entry : null);
  const stepId = () => item()?.current_step_id ?? '';
  const step = () => template()?.steps?.find((s) => s.id === stepId());
  const isGate = () => (step()?.type ?? entry()?.stepType) === 'gate';
  const gate = createGateSubject(() => {
    const w = item();
    if (!w || !isGate()) return undefined;
    return { itemId: w.id, stepId: w.current_step_id, version: w.updated_at, needsSubject: !!step()?.approval?.subject };
  });
  const sName = (s: string) => (template() ? stepName(template(), s) : s);
  const sColor = (s: string) => toneColor(stepTone(template(), s));
  const canWrite = () => item()?.can_write ?? true;
  const canComment = () => item()?.can_comment ?? canWrite();

  const act = createItemActivity({
    itemId: id,
    get instanceId() {
      return item()?.instance_id;
    },
    get version() {
      return `${item()?.updated_at ?? ''}|${stepId()}`;
    },
    get directory() {
      return props.directory;
    },
    draft: draft.comment,
  });

  const title = () => item()?.title || entry()?.title || id;
  const workflow = () => instance()?.name || entry()?.instanceName || '';
  const priority = () => item()?.priority || entry()?.priority || 'normal';
  /** The gate waits for this very person. */
  const mine = () =>
    isGate() && canWrite() &&
    ((gate.ready() && !gate.error() && gate.canApprove()) || ['approval', 'both'].includes(entry()?.actionKind ?? ''));

  /** Runs a change. `explained` tells whether a refusal already shows elsewhere. */
  async function run(fn: (w: WorkItem) => Promise<WorkItem>, explained?: (err: unknown) => Promise<boolean>) {
    const w = untrack(item);
    if (!w || untrack(() => props.busy)) return;
    props.setBusy(true);
    setError('');
    try {
      const next = await fn(w);
      setItem(next);
      props.onChanged(next);
      return true;
    } catch (err) {
      if (!(await explained?.(err))) setError(errorText(err));
      return false;
    } finally {
      props.setBusy(false);
    }
  }

  /** What was written went along with the move. */
  function sent(ok: boolean | undefined) {
    if (!ok) return;
    draft.setResponse('');
    draft.setReason('');
    draft.setMove('');
  }

  /** Stores the typed response on the item first, when there is one. */
  async function saveResponse(w: WorkItem): Promise<WorkItem> {
    const text = untrack(draft.response).trim();
    if (!text) return w;
    return workItemsAPI.patch(w.id, { fields_patch: { response: text }, expected_updated_at: w.updated_at });
  }

  /** The reason, if the move asked for one. */
  const reasonFor = (move: string) => (untrack(draft.move) === move ? untrack(draft.reason).trim() : '');

  const transition = async (tr: Transition) =>
    sent(await run(async (w) => workItemsAPI.transition((await saveResponse(w)).id, tr.id, reasonFor(tr.id))));

  const reject = async () => sent(await run(async (w) => workItemsAPI.reject((await saveResponse(w)).id, reasonFor('reject'))));

  const approve = async () => {
    const digest = untrack(gate.subject)?.digest;
    gate.acknowledge();
    sent(
      await run(
        (w) => {
          const text = untrack(draft.response).trim();
          return workItemsAPI.approve(w.id, undefined, text ? { response: text } : undefined, digest);
        },
        async (err) => {
          if (!(err instanceof FlowAPIError) || err.status !== 409) return false;
          const changed = await gate.reload(digest);
          // It may have been refused because the item has moved on.
          void refetchItem();
          return changed;
        }
      )
    );
  };

  const assign = (principal: string) => {
    const w = item();
    if (!w || principal === (w.assigned_agent_id ?? '')) return;
    void run((cur) => workItemsAPI.patch(cur.id, { assigned_agent_id: principal, expected_updated_at: cur.updated_at }));
  };

  const moves = createMemo((): Move[] => {
    const t = template();
    if (!item() || !t || !canWrite()) return [];
    const all = outgoingTransitions(t, stepId());
    const forward = forwardTransition(t, stepId());
    const of = (tr: Transition): Move => ({
      id: tr.id,
      label: `${tr.name || tr.key}${isBlockMove(tr) ? '…' : ''}`,
      forward: tr.id === forward?.id,
      destructive: isDestructiveTransition(t, tr),
      reason: asksReason(t, tr.id) || isBlockMove(tr),
      blocks: isBlockMove(tr),
      disabled: props.busy,
      transition: tr,
      run: () => void transition(tr),
    });
    if (!isGate()) return all.map(of);
    const out: Move[] = [];
    if (gate.canReject()) out.push({ id: 'reject', label: 'Reject', forward: false, destructive: false, reason: true, disabled: props.busy, run: () => void reject() });
    if (gate.canApprove() || gate.missing()) {
      out.push({ id: 'approve', label: 'Approve', forward: true, destructive: false, reason: false, disabled: props.busy || !gate.ready(), run: () => void approve() });
    }
    // The server lets only these leave a gate without an approval.
    return [...out, ...all.filter((tr) => requiresReason(t, tr.id)).map((tr) => ({ ...of(tr), forward: false }))];
  });
  /** At most two buttons, the forward one at the end; a narrow window has room for one. */
  const shown = createMemo(() => {
    const ahead = moves().filter((m) => m.forward);
    const others = moves().filter((m) => !m.forward).sort((a, b) => Number(a.destructive) - Number(b.destructive));
    return [...others.slice(0, (narrow() ? 1 : 2) - ahead.length), ...ahead];
  });
  const folded = createMemo(() => moves().filter((m) => !shown().includes(m)));
  /** The move whose reason is being written. */
  const asking = createMemo(() => moves().find((m) => m.reason && m.id === draft.move()));
  const blocking = () => !!asking()?.blocks;
  const askingHere = () => (blocking() ? undefined : asking());
  const terminal = () => !!template() && !isGate() && outgoingTransitions(template(), stepId()).length === 0;

  let reasonInput: HTMLElement | undefined;
  let movesRow: HTMLElement | undefined;
  // The component renders a native field and cannot take focus itself.
  const focusReason = () => requestAnimationFrame(() => (reasonInput?.querySelector('input') ?? reasonInput)?.focus());
  /** Makes the move, or first asks for the reason it needs. */
  function choose(m: Move) {
    setError('');
    if (!m.reason) {
      m.run();
      return;
    }
    draft.setMove(m.id);
    if (!m.blocks) focusReason();
  }
  function confirm() {
    const m = untrack(asking);
    if (!m || m.disabled) return;
    if (untrack(draft.reason).trim()) m.run();
    else focusReason();
  }
  function cancelReason() {
    const id = untrack(draft.move);
    draft.setMove('');
    draft.setReason('');
    // Back to the button it came from: the move's own, or the menu's.
    requestAnimationFrame(() => {
      const buttons = Array.from(movesRow?.querySelectorAll<HTMLElement>('void-button') ?? []);
      const from = buttons.find((b) => (b.dataset.transition ?? b.dataset.action) === id) ?? buttons.find((b) => b.dataset.action === 'more');
      from?.focus();
    });
  }

  const ctx: BlockContext = {
    get item() { return item()!; },
    get instance() { return instance(); },
    get template() { return template(); },
    get directory() { return props.directory; },
    get disabled() { return props.busy || !canWrite(); },
    get canWrite() { return canWrite(); },
    get canComment() { return canComment(); },
    get deciding() { return isGate(); },
    get answerable() { return canWrite() && !!template() && !terminal(); },
    act,
    gate,
    draft,
    onAssign: assign,
  };

  const lastMessage = createMemo(() => {
    const c = [...(act.comments() ?? [])].reverse().find((x) => !x.deleted);
    return c ? previewText(c.body) || act.commentAttachments(c)[0]?.filename || '' : '';
  });
  const discussion = () => <Discussion act={act} stepName={sName} stepColor={sColor} readOnly={!canComment()} />;

  return (
    // Takes the focus as the window opens: the ring then waits for the Tab key.
    <div class="flow-qv-window" tabindex="-1" autofocus ref={releaseFocusOnCleanup()}>
      <div class="flow-qv-head">
        <div class="flow-qv-title">
          <void-dialog-title title={title()}>{title()}</void-dialog-title>
          <void-dialog-description>
            <ItemID id={id} />
            {workflow() ? ` · ${workflow()}` : ''}
          </void-dialog-description>
        </div>
        <div class="flow-qv-tools">
          <void-button variant="ghost">
            <a
              href={props.detailHref(id)}
              data-action="open-detail"
              onClick={(e: MouseEvent) => {
                if (!isPlainClick(e)) return;
                e.preventDefault();
                props.onOpenDetail(id);
              }}
            >
              <svg {...ICON}><path d="M14 4h6v6M20 4l-7 7M10 20H4v-6M4 20l7-7" /></svg>
              Open full page
            </a>
          </void-button>
          <void-button variant="ghost" data-action="close" aria-label="Close" title="Close" onClick={() => props.close()}>
            <CloseIcon />
          </void-button>
        </div>
        <div class="flow-qv-state">
          <Show
            when={template() && item()}
            fallback={<void-state color={toneColor(entry()?.tone)} data-testid="quick-view-step">{entry()?.status || stepId()}</void-state>}
          >
            <void-state color={sColor(stepId())} data-step={stepId()} data-testid="quick-view-step" title={sName(stepId())}>
              {mine() ? 'Waiting for your decision' : sName(stepId())}
            </void-state>
          </Show>
          <Show when={priorityColor(priority())}><PriorityLabel priority={priority()} /></Show>
        </div>
        <div class="flow-qv-moves" data-testid="quick-view-moves" ref={(el: HTMLElement) => (movesRow = el)}>
          <Show when={!askingHere()}>
            <For each={shown()} keyed={(m) => m.id}>
              {(m) => (
                <void-button
                  variant={m().forward ? 'filled' : 'outline'}
                  data-action={m().transition ? 'transition' : m().id}
                  data-transition={m().transition?.id}
                  data-transition-key={m().transition?.key}
                  disabled={m().disabled}
                  onClick={() => choose(m())}
                >
                  {m().label}
                </void-button>
              )}
            </For>
            <OverflowMenu
              variant="outline"
              actions={folded().map((m) => ({
                id: m.transition ? 'transition' : m.id,
                transition: m.transition?.id,
                label: m.label,
                destructive: m.destructive,
                disabled: m.disabled,
                onSelect: () => choose(m),
              }))}
            />
          </Show>
        </div>
        <Show when={askingHere()}>
          {(m) => (
            <div class="flow-qv-reason" role="group" aria-label={m().label} data-testid="reason-box" ref={releaseFocusOnCleanup()}>
              <void-field label={reasonQuestion(m().label)}>
                <void-input
                  name="reason"
                  value={draft.reason()}
                  disabled={props.busy}
                  ref={[
                    (el: HTMLElement) => {
                      reasonInput = el;
                    },
                    listen('void-input', (e: Event) => draft.setReason(eventValue(e))),
                    listen('keydown', (e: KeyboardEvent) => {
                      if (e.key === 'Enter' && !e.isComposing) confirm();
                    }),
                  ]}
                ></void-input>
              </void-field>
              <div>
                <void-button variant="outline" data-action="cancel-move" disabled={props.busy} onClick={cancelReason}>Cancel</void-button>
                {/* A move that asks why never goes forward, so it is not green here either. */}
                <void-button variant="outline" data-action="confirm-move" disabled={props.busy} onClick={confirm}>{m().label}</void-button>
              </div>
            </div>
          )}
        </Show>
        <Show when={error() && !blocking()}>
          <void-banner color="error"><void-banner-description>{error()}</void-banner-description></void-banner>
        </Show>
      </div>

      <BlockDialog
        open={blocking()}
        reason={draft.reason()}
        busy={props.busy}
        error={error()}
        onReason={draft.setReason}
        onBlock={confirm}
        onCancel={cancelReason}
      />

      <void-dialog-body class="flow-qv-body" data-discussion={hidden() ? 'hidden' : 'shown'}>
        <div class="flow-qv-main" tabindex="0" role="region" aria-label={title()}>
          <Show when={item.error && !item()}>
            <void-banner color="error">
              <void-banner-description>Failed to load {id}: {errorText(item.error)}</void-banner-description>
            </void-banner>
          </Show>
          <Show when={item() ? !layoutKnown() : item.loading}><void-skeleton shape="text" /></Show>
          <Show when={item() && layoutKnown()}><QuickViewBlocks ctx={ctx} /></Show>
        </div>
        <Show when={!narrow()}>
          <aside class="flow-qv-side" aria-label="Discussion">
            <div class="flow-qv-side-head">
              <Show when={!hidden()}><h3>Discussion</h3></Show>
              <void-button
                variant="ghost"
                size="sm"
                data-action="toggle-discussion"
                aria-expanded={hidden() ? 'false' : 'true'}
                aria-label={hidden() ? 'Show discussion' : 'Hide discussion'}
                title={hidden() ? 'Show discussion' : 'Hide discussion'}
                onClick={() => {
                  const next = !hidden();
                  setHidden(next);
                  rememberDiscussion(next);
                }}
              >
                <svg {...ICON}><path d={hidden() ? 'M4 4h16v16H4zM15 4v16M11 9l-3 3 3 3' : 'M4 4h16v16H4zM15 4v16M8 9l3 3-3 3'} /></svg>
              </void-button>
            </div>
            <Show when={!hidden()}>{discussion()}</Show>
          </aside>
        </Show>
      </void-dialog-body>

      <Show when={narrow()}>
        <button type="button" class="flow-qv-bar" data-action="open-discussion" onClick={() => setDrawer(true)}>
          <svg {...ICON}><path d="M20 11.5a8 8 0 0 1-11.6 7.1L4 20l1.4-4.2A8 8 0 1 1 20 11.5z" /></svg>
          <strong>Discussion</strong>
          <span data-last-message="">{lastMessage()}</span>
          <svg {...ICON}><path d="M9 5l7 7-7 7" /></svg>
        </button>
        <void-drawer
          class="flow-qv-drawer"
          side="bottom"
          open={drawer() || undefined}
          data-drawer="discussion"
          ref={[
            (el: HTMLElement) => {
              drawerEl = el;
            },
            listen('void-close', closeDrawer),
            followKeyboard(),
          ]}
        >
          <void-drawer-title>
            Discussion
            <void-button variant="ghost" size="sm" data-action="close-discussion" aria-label="Close" title="Close" onClick={closeDrawer}>
              <CloseIcon />
            </void-button>
          </void-drawer-title>
          <void-drawer-body><Show when={drawer()}>{discussion()}</Show></void-drawer-body>
        </void-drawer>
      </Show>
    </div>
  );
}

/** Ref directive: keeps the drawer above the on-screen keyboard, which covers the page without resizing it. */
function followKeyboard() {
  // Setup phase, as in `listen`: runs under the component's owner, which the ref callback itself does not have.
  const view = window.visualViewport;
  let target: HTMLElement | undefined;
  const update = () => {
    if (!view) return;
    // Zoomed in, the visual viewport is smaller without any keyboard.
    const covered = view.scale > 1 ? 0 : Math.max(0, window.innerHeight - view.height - view.offsetTop);
    target?.style.setProperty('--flow-qv-keyboard', `${covered}px`);
  };
  onCleanup(() => {
    view?.removeEventListener('resize', update);
    view?.removeEventListener('scroll', update);
  });
  return (el: HTMLElement) => {
    target = el;
    update();
    view?.addEventListener('resize', update);
    view?.addEventListener('scroll', update);
  };
}
