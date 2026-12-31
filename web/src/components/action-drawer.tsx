// SPDX-License-Identifier: Apache-2.0
// Slide-over drawer of the issue queue: what an item asks for, and one-click
// answers (complete / decline or another transition, approve / reject at a
// gate) with a note, without leaving the queue.
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { PriorityLabel } from './priority-label';
import { StepState } from './step-state';
import { stepTone, toneColor } from '../lib/step-tone';
import { AssigneePicker } from './assignee-picker';
import { GateSubject, hasGateSubject } from './gate-subject';
import { Markdown } from './markdown';
import { SharkfinButton, WorkItemActivity } from './work-item-activity';
import { FlowAPIError } from '../client';
import { actionLinks } from '../lib/action-urls';
import { useBusy } from '../lib/busy';
import { formatDateTime } from '../lib/datetime';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { formatFieldValue } from '../lib/fields';
import { createGateSubject } from '../lib/gate-subject';
import { ItemID } from './primitives/item-id';
import { OverflowMenu } from './primitives/overflow-menu';
import { TagList } from './tag-list';
import { actionBadge } from '../lib/queue-filters';
import { createResource } from '../lib/resource';
import { fetchInstance } from '../stores/instances';
import { assigneeLabel, type PrincipalDirectory } from '../stores/principals';
import { timestampISO, type SearchEntry } from '../stores/search';
import { fetchTemplate, isNegativeTransition, outgoingTransitions, requiresReason, stepName, type Transition } from '../stores/templates';
import { workItemsAPI, type WorkItem } from '../stores/work-items';

interface Props {
  /** The item shown; the drawer is open while it is set. */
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

/** Fields shown in their own places, not in the key-field list. */
const SHOWN_ELSEWHERE = new Set(['instructions', 'action_urls', 'requester', 'due_at', 'response', 'notify_channel']);

/** Moves shown as buttons in the drawer's footer; the others are in its menu. */
const MOVES_SHOWN = 2;

export function ActionDrawer(props: Props) {
  const [item, { mutate: setItem, refetch: refetchItem }] = createResource(() => props.itemId ?? undefined, (id) => workItemsAPI.get(id));
  const [instance] = createResource(() => item()?.instance_id, fetchInstance);
  const [template] = createResource(() => instance()?.template_id, fetchTemplate);

  const [reason, setReason] = createSignal('');
  const [response, setResponse] = createSignal('');
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal('');

  useBusy(() => !!props.itemId && (busy() || reason().trim() !== '' || response().trim() !== ''));
  // A draft belongs to one item: start fresh when another opens.
  createEffect(
    () => props.itemId,
    () => {
      setReason('');
      setResponse('');
      setError('');
    }
  );

  const current = () => {
    const w = item();
    return w && w.id === props.itemId ? w : null;
  };
  const entry = () => (props.entry && props.entry.id === props.itemId ? props.entry : null);
  const step = () => template()?.steps?.find((s) => s.id === current()?.current_step_id);
  const isGate = () => (step()?.type ?? entry()?.stepType) === 'gate';
  const gate = createGateSubject(() => {
    const w = current();
    if (!w || !isGate()) return undefined;
    return { itemId: w.id, stepId: w.current_step_id, version: w.updated_at, needsSubject: !!step()?.approval?.subject };
  });
  const transitions = createMemo(() => outgoingTransitions(template(), current()?.current_step_id ?? ''));
  const fields = () => (current()?.fields ?? {}) as Record<string, unknown>;
  const str = (k: string) => {
    const v = fields()[k];
    return typeof v === 'string' ? v : '';
  };
  const links = createMemo(() => actionLinks(current()?.fields));
  const keyFields = createMemo(() =>
    Object.entries(fields()).filter(([k, v]) => !SHOWN_ELSEWHERE.has(k) && v !== null && v !== undefined && v !== '')
  );
  const title = () => current()?.title || entry()?.title || props.itemId || '';
  const priority = () => current()?.priority || entry()?.priority || 'normal';
  const due = () => str('due_at') || entry()?.dueAt || '';
  const requester = () => str('requester') || entry()?.requester || '';
  const badge = () => actionBadge(entry()?.actionKind);
  const ready = () => !!current() && !busy();
  const terminal = () => !!template() && !isGate() && transitions().length === 0;

  function reset() {
    setReason('');
    setResponse('');
    setError('');
  }

  function close() {
    reset();
    props.onClose();
  }

  /** Runs a change. `explained` tells whether a refusal already shows elsewhere. */
  async function run(fn: (w: WorkItem) => Promise<WorkItem>, explained?: (err: unknown) => Promise<boolean>) {
    const w = current();
    if (!w || busy()) return;
    setBusy(true);
    setError('');
    try {
      const next = await fn(w);
      setItem(next);
      reset();
      props.onChanged(next);
    } catch (err) {
      if (!(await explained?.(err))) setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  /** Stores the typed response on the item (fields.response) first, when there is one. */
  async function saveResponse(w: WorkItem): Promise<WorkItem> {
    const text = untrack(response).trim();
    if (!text) return w;
    return workItemsAPI.patch(w.id, { fields_patch: { response: text }, expected_updated_at: w.updated_at });
  }

  const transition = (tr: Transition) =>
    run(async (w) => {
      const latest = await saveResponse(w);
      return workItemsAPI.transition(latest.id, tr.id, reason().trim());
    });

  const approve = () => {
    const digest = gate.subject()?.digest;
    gate.acknowledge();
    return run(
      (w) => {
        const text = response().trim();
        return workItemsAPI.approve(w.id, reason().trim(), text ? { response: text } : undefined, digest);
      },
      async (err) => {
        if (!(err instanceof FlowAPIError) || err.status !== 409) return false;
        const changed = await gate.reload(digest);
        // It may have been refused because the item has moved on.
        void refetchItem();
        return changed;
      }
    );
  };

  const reject = () =>
    run(async (w) => {
      const latest = await saveResponse(w);
      return workItemsAPI.reject(latest.id, reason().trim());
    });

  const assign = (principal: string) => {
    const w = current();
    if (!w || principal === (w.assigned_agent_id ?? '')) return;
    void run((cur) => workItemsAPI.patch(cur.id, { assigned_agent_id: principal, expected_updated_at: cur.updated_at }));
  };

  return (
    <void-drawer
      side="right"
      size="lg"
      open={props.itemId ? true : undefined}
      data-drawer="action"
      ref={listen('void-close', (e: Event) => {
        // The queue owns open state: keep the drawer up while an action runs.
        if (busy()) {
          e.preventDefault();
          return;
        }
        close();
      })}
    >
      <void-drawer-title>{title()}</void-drawer-title>
      <void-drawer-description>
        <span data-void-type="caption">
          <Show when={props.itemId}><ItemID id={props.itemId!} /></Show>
          <Show when={entry()?.projectName || entry()?.projectId}>{` · ${entry()!.projectName || entry()!.projectId}`}</Show>
          <Show when={instance()?.name || entry()?.instanceName}>{` · ${instance()?.name || entry()!.instanceName}`}</Show>
        </span>
      </void-drawer-description>
      <void-drawer-body>
        <Show when={props.itemId}>
          <void-stack gap="stack">
            <Show when={item.error && !current()}>
              <void-banner color="error">
                <void-banner-description>Failed to load {props.itemId}: {errorText(item.error)}</void-banner-description>
              </void-banner>
            </Show>

            <void-actions>
              <Show
                when={template() && current()}
                fallback={<void-state color={toneColor(entry()?.tone)} data-testid="drawer-step">{entry()?.status || current()?.current_step_id || ''}</void-state>}
              >
                <StepState template={template()} stepId={current()!.current_step_id} data-testid="drawer-step" />
              </Show>
              <Show when={badge()}>
                <void-badge size="sm" color={badge()!.color} data-testid="drawer-action-kind">{badge()!.label}</void-badge>
              </Show>
              <PriorityLabel priority={priority()} />
              <TagList tags={current()?.tags} />
              <void-spacer></void-spacer>
              <SharkfinButton link={current()?.sharkfin} />
            </void-actions>

            <section data-drawer-section="header" aria-label="Summary">
              <void-description-list columns="2">
                <dl>
                  <div>
                    <dt>Due</dt>
                    <dd data-field="due_at">{due() ? formatDateTime(due()) : 'No due date'}</dd>
                  </div>
                  <div>
                    <dt>Requester</dt>
                    <dd data-field="requester">{requester() ? assigneeLabel(props.directory?.principals, requester()) : 'None'}</dd>
                  </div>
                  <div>
                    <dt>Updated</dt>
                    <dd>{formatDateTime(current()?.updated_at || timestampISO(entry()?.updatedAt))}</dd>
                  </div>
                  <div>
                    <dt>Workflow</dt>
                    <dd>{instance()?.name || entry()?.instanceName || current()?.instance_id || 'None'}</dd>
                  </div>
                </dl>
              </void-description-list>
              <void-field label="Assignee">
                <AssigneePicker
                  value={current()?.assigned_agent_id ?? entry()?.assignedAgentId ?? ''}
                  directory={props.directory}
                  disabled={!ready()}
                  onChange={assign}
                />
              </void-field>
            </section>

            <Show when={!current() && item.loading}>
              <void-skeleton shape="text" />
            </Show>

            <Show when={current()}>
              <section data-drawer-section="instructions" aria-label="Instructions">
                <void-stack gap="tight">
                  <h3>Instructions</h3>
                  <Show
                    when={str('instructions') || current()!.description}
                    fallback={<span data-void-type="caption">No description.</span>}
                  >
                    <Show when={str('instructions')}>
                      <div data-field="instructions"><Markdown text={str('instructions')} compact /></div>
                    </Show>
                    <Show when={current()!.description}>
                      <div data-field="description"><Markdown text={current()!.description} compact /></div>
                    </Show>
                  </Show>
                </void-stack>
              </section>

              <Show when={links().length > 0}>
                <section data-drawer-section="links" aria-label="Action links">
                  <void-stack gap="tight">
                    <h3>Links</h3>
                    <void-actions>
                      <For each={links()}>
                        {(l) => (
                          <void-button variant="outline" size="sm">
                            <a href={l.url} target="_blank" rel="noopener noreferrer" data-action-url="">
                              {l.label} ↗
                            </a>
                          </void-button>
                        )}
                      </For>
                    </void-actions>
                  </void-stack>
                </section>
              </Show>

              <Show when={keyFields().length > 0 || str('response')}>
                <section data-drawer-section="fields" aria-label="Fields">
                  <void-description-list justify="start">
                    <dl>
                      <Show when={str('response')}>
                        <div>
                          <dt>Response</dt>
                          <dd data-field="response">{str('response')}</dd>
                        </div>
                      </Show>
                      <For each={keyFields()}>
                        {([k, v]) => (
                          <div>
                            <dt>{k}</dt>
                            <dd>{formatFieldValue(v) || 'None'}</dd>
                          </div>
                        )}
                      </For>
                    </dl>
                  </void-description-list>
                </section>
              </Show>

              <WorkItemActivity
                itemId={current()!.id}
                version={`${current()!.updated_at}|${current()!.current_step_id}`}
                directory={props.directory}
                stepName={(id) => (template() ? stepName(template(), id) : id)}
                stepColor={(id) => toneColor(stepTone(template(), id))}
                compact
              />

              <Show when={hasGateSubject(gate)}>
                <section data-drawer-section="gate-subject" aria-label="Approval subject">
                  <void-stack gap="tight">
                    <h3>What this gate approves</h3>
                    <GateSubject state={gate} />
                  </void-stack>
                </section>
              </Show>

              <section data-drawer-section="respond" aria-label="Respond">
                <void-stack gap="inside">
                  <void-field label="Response">
                    <void-textarea
                      name="response"
                      rows={3}
                      autosize
                      value={response()}
                      disabled={!ready() || terminal()}
                      ref={listen('void-input', (e: Event) => setResponse(eventValue(e)))}
                    ></void-textarea>
                    <void-field-helper>Saved on the item as fields.response.</void-field-helper>
                  </void-field>
                  <void-field label="Note">
                    <void-input
                      name="reason"
                      value={reason()}
                      disabled={!ready() || terminal()}
                      ref={listen('void-input', (e: Event) => setReason(eventValue(e)))}
                    ></void-input>
                    <void-field-helper>Recorded with the action in the item's history.</void-field-helper>
                  </void-field>
                  <Show when={error()}>
                    <void-banner color="error">
                      <void-banner-description>{error()}</void-banner-description>
                    </void-banner>
                  </Show>
                </void-stack>
              </section>
            </Show>
          </void-stack>
        </Show>
      </void-drawer-body>
      <void-drawer-actions>
        <Show when={props.itemId}>
          <a
            href={props.detailHref(props.itemId!)}
            data-action="open-detail"
            onClick={(e: MouseEvent) => {
              if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
              e.preventDefault();
              const id = props.itemId!;
              reset();
              props.onOpenDetail(id);
            }}
          >
            Open full page
          </a>
        </Show>
        <void-spacer></void-spacer>
        <Show when={isGate() && current()}>
          <void-button variant="outline" color="error" data-action="reject" disabled={!ready()} onClick={() => void reject()}>
            Reject
          </void-button>
          <void-button variant="filled" color="success" data-action="approve" disabled={!ready() || !gate.ready()} onClick={() => void approve()}>
            Approve
          </void-button>
        </Show>
        <Show when={!isGate()}>
          <For each={transitions().slice(0, MOVES_SHOWN)}>
            {(tr) => (
              <void-button
                variant={isNegativeTransition(tr) ? 'outline' : 'filled'}
                color={isNegativeTransition(tr) ? 'error' : undefined}
                data-transition={tr.id}
                data-transition-key={tr.key}
                disabled={!ready() || (requiresReason(template(), tr.id) && !reason().trim())}
                onClick={() => void transition(tr)}
              >
                {tr.name || tr.key}
              </void-button>
            )}
          </For>
          <OverflowMenu
            actions={transitions().slice(MOVES_SHOWN).map((tr) => ({
              id: 'transition',
              transition: tr.id,
              label: tr.name || tr.key,
              destructive: isNegativeTransition(tr),
              disabled: !ready() || (requiresReason(template(), tr.id) && !reason().trim()),
              onSelect: () => void transition(tr),
            }))}
          />
        </Show>
        <Show when={terminal()}>
          <span data-void-type="caption">No actions available at this step.</span>
        </Show>
      </void-drawer-actions>
    </void-drawer>
  );
}
