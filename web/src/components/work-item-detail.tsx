// SPDX-License-Identifier: Apache-2.0
// Shared editable work item detail view (/flow/work-items/<id>). Every
// workspace view opens items here; it owns editing, transitions, gate
// approvals, links and history.
import { createEffect, createMemo, createSignal, For, Show, untrack } from 'solid-js';
import { FieldEditor } from './primitives/field-editor';
import { FlowAPIError } from '../client';
import { errorText } from '../lib/errors';
import { compareRank, isBelowCutlineStarted, isStartTransition, itemHorizon } from '../lib/planning';
import { fetchInstanceMilestones, milestoneLabel } from '../stores/milestones';
import { useBusy } from '../lib/busy';
import { buildCombineLinks, openCombineRoute } from '../lib/combine-links';
import { diffFields } from '../lib/fields';
import {
  approvalDraftEdited,
  buildApprovalPatch,
  initialApprovalDraft,
  wakeValueError,
  type AdhocRow,
  type ApprovalDraft,
} from '../lib/approval-fields';
import { formatDateTime } from '../lib/datetime';
import { ScheduledWakes } from './scheduled-wakes';
import { createResource } from '../lib/resource';
import { mergeUIConfig, parseUIConfig } from '../lib/ui-config';
import { fetchInstance } from '../stores/instances';
import { fetchTemplate, gateWakeFields, outgoingTransitions, requiresReason, stepName } from '../stores/templates';
import {
  createWorkItemHistoryStore,
  PRIORITIES,
  workItemsAPI,
  type ExternalLink,
  type PatchWorkItemBody,
  type PlacementBody,
  type Priority,
  type WorkItem,
} from '../stores/work-items';

interface Props {
  itemId: string;
  /** Optional already-loaded copy, shown while the fresh copy loads. */
  initial?: WorkItem | null;
  onBack: () => void;
  onChanged?: (item: WorkItem) => void;
}

interface Draft {
  title: string;
  description: string;
  priority: string;
  assigned_agent_id: string;
  fields: Record<string, unknown>;
}

function toDraft(w: WorkItem): Draft {
  return {
    title: w.title ?? '',
    description: w.description ?? '',
    priority: w.priority || 'normal',
    assigned_agent_id: w.assigned_agent_id ?? '',
    fields: { ...(w.fields ?? {}) },
  };
}

/** Builds the minimal PATCH body for the edits in `d` relative to `w`. */
export function buildPatch(w: WorkItem, d: Draft): PatchWorkItemBody | null {
  const body: PatchWorkItemBody = {};
  if (d.title !== (w.title ?? '')) body.title = d.title;
  if (d.description !== (w.description ?? '')) body.description = d.description;
  if (d.priority !== (w.priority || 'normal')) body.priority = d.priority as Priority;
  if (d.assigned_agent_id !== (w.assigned_agent_id ?? '')) body.assigned_agent_id = d.assigned_agent_id;
  const fp = diffFields(w.fields ?? {}, d.fields);
  if (Object.keys(fp).length > 0) body.fields_patch = fp;
  if (Object.keys(body).length === 0) return null;
  body.expected_updated_at = w.updated_at;
  return body;
}

/** Local-time preview of a full RFC 3339 wake value, or '' for anything else. */
function wakePreview(v: string | undefined): string {
  const t = (v ?? '').trim();
  if (!/^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}/.test(t)) return '';
  const d = new Date(t);
  return Number.isNaN(d.getTime()) ? '' : formatDateTime(t);
}

export function WorkItemDetail(props: Props) {
  const [item, { mutate: setItem, refetch: refetchItem }] = createResource(
    () => props.itemId,
    (id) => workItemsAPI.get(id),
    { initialValue: untrack(() => (props.initial && props.initial.id === props.itemId ? props.initial : undefined)) }
  );
  const [instance] = createResource(() => item()?.instance_id, fetchInstance);
  const [template] = createResource(() => instance()?.template_id, fetchTemplate);
  const [links] = createResource(
    () => item() && { id: item()!.id, v: item()!.updated_at },
    async (src): Promise<ExternalLink[]> => {
      try {
        return (await workItemsAPI.links(src.id)) ?? [];
      } catch {
        return [];
      }
    }
  );
  const [milestones] = createResource(() => instance() ?? undefined, (inst) => fetchInstanceMilestones(inst));
  const { history } = createWorkItemHistoryStore(() => item()?.id ?? null, () => item()?.current_step_id);

  const config = createMemo(() => mergeUIConfig(parseUIConfig(instance()?.ui_config), parseUIConfig(template()?.ui_config)));

  const currentStep = () => template()?.steps?.find((s) => s.id === item()?.current_step_id);
  const [draft, setDraft] = createSignal<Draft | null>(null);
  // Reset the draft whenever a new version of the item arrives.
  const version = createMemo(() => item()?.updated_at);
  createEffect(version, () => {
    const w = untrack(item);
    if (w) setDraft(toDraft(w));
  });
  const patchBody = createMemo(() => {
    const w = item();
    const d = draft();
    return w && d ? buildPatch(w, d) : null;
  });
  const dirty = () => patchBody() !== null;

  const [fieldsValid, setFieldsValid] = createSignal(true);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal('');
  const [conflict, setConflict] = createSignal(false);
  const [saved, setSaved] = createSignal(false);
  const [comment, setComment] = createSignal('');

  // Inline gate approval fields (timed-wake times and ad-hoc fields).
  const isGate = () => currentStep()?.type === 'gate';
  const wakeFields = createMemo(() => (isGate() ? gateWakeFields(template(), item()?.current_step_id ?? '') : []));
  const [approval, setApproval] = createSignal<ApprovalDraft | null>(null);
  createEffect(
    () => `${version()}|${item()?.current_step_id}|${isGate()}|${wakeFields().map((f) => f.at_field).join(',')}`,
    () => {
      const w = untrack(item);
      setApproval(w && untrack(isGate) ? initialApprovalDraft(w.fields, untrack(wakeFields).map((f) => f.at_field)) : null);
    }
  );
  const approvalEdited = () => approvalDraftEdited(item()?.fields, approval());
  const approvalErrors = createMemo(() => {
    const d = approval();
    if (!d) return {} as Record<string, string>;
    const errs: Record<string, string> = {};
    for (const f of wakeFields()) {
      const e = wakeValueError(d.wake[f.at_field] ?? '', f.allowsDate);
      if (e) errs[f.at_field] = e;
    }
    d.adhoc.forEach((r, i) => {
      if (!r.key.trim() && r.value.trim()) errs[`adhoc:${i}`] = 'Name the field';
    });
    return errs;
  });
  const approvalValid = () => Object.keys(approvalErrors()).length === 0;
  function setWake(field: string, value: string) {
    setApproval((d) => (d ? { ...d, wake: { ...d.wake, [field]: value } } : d));
  }
  function setAdhoc(i: number, row: Partial<AdhocRow>) {
    setApproval((d) => (d ? { ...d, adhoc: d.adhoc.map((r, j) => (j === i ? { ...r, ...row } : r)) } : d));
  }
  function addAdhoc() {
    setApproval((d) => (d ? { ...d, adhoc: [...d.adhoc, { key: '', value: '' }] } : d));
  }
  function removeAdhoc(i: number) {
    setApproval((d) => (d ? { ...d, adhoc: d.adhoc.filter((_, j) => j !== i) } : d));
  }
  function approve() {
    const w = item()!;
    const d = approval();
    const patch = d ? buildApprovalPatch(w.fields, d) : {};
    return act(() => workItemsAPI.approve(w.id, comment(), patch));
  }

  // Unparseable field text is not part of the draft yet, so `dirty` misses it.
  useBusy(() => dirty() || !fieldsValid() || busy() || comment().trim() !== '' || approvalEdited());

  function update<K extends keyof Draft>(key: K, value: Draft[K]) {
    setSaved(false);
    setDraft((d) => (d ? { ...d, [key]: value } : d));
  }

  function accept(next: WorkItem) {
    setItem(next);
    setDraft(toDraft(next));
    props.onChanged?.(next);
  }

  async function save() {
    const w = item();
    const body = patchBody();
    if (!w || !body || !fieldsValid() || !draft()!.title.trim()) return;
    setBusy(true);
    setError('');
    setConflict(false);
    try {
      accept(await workItemsAPI.patch(w.id, body));
      setSaved(true);
    } catch (err) {
      if (err instanceof FlowAPIError && err.status === 409) setConflict(true);
      else setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  async function reload() {
    setConflict(false);
    setError('');
    const fresh = await refetchItem();
    if (fresh) setDraft(toDraft(fresh));
  }

  async function act(fn: () => Promise<WorkItem>) {
    setBusy(true);
    setError('');
    try {
      accept(await fn());
      setComment('');
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  const transitions = () => outgoingTransitions(template(), item()?.current_step_id ?? '');
  const sName = (id: string) => stepName(template(), id);
  const allLinks = () => {
    const fromList = links() ?? [];
    return fromList.length > 0 ? fromList : item()?.external_links ?? [];
  };
  const combine = createMemo(() => buildCombineLinks(item(), instance(), allLinks()));

  // Planning: milestone, bucket and rank.
  const milestoneById = createMemo(() => new Map((milestones() ?? []).map((m) => [m.id, m])));
  const openMilestones = () => (milestones() ?? []).filter((m) => m.status !== 'completed');
  const iced = () => item()?.bucket === 'icebox';
  const currentMilestone = () => {
    const id = item()?.milestone_id;
    return id ? milestoneById().get(id) : undefined;
  };
  const horizon = () => (item() ? itemHorizon(item()!, milestoneById()) : 'unassigned');
  const belowCutline = () => !!item() && isBelowCutlineStarted(template(), item()!, milestoneById());
  const planLocked = () => busy() || dirty();

  function place(body: PlacementBody) {
    return act(() => workItemsAPI.place(item()!.id, body));
  }

  /** Moves the item to the top or bottom of its milestone/bucket group. */
  async function placeAtEdge(edge: 'top' | 'bottom') {
    const w = item();
    if (!w) return;
    await act(async () => {
      const q = w.bucket === 'icebox' ? { bucket: 'icebox' as const } : w.milestone_id ? { milestone_id: w.milestone_id } : { horizon: 'unassigned' as const };
      const group = ((await workItemsAPI.listByInstance(w.instance_id, q)) ?? []).filter((i) => i.id !== w.id).sort(compareRank);
      if (group.length === 0) return w;
      return workItemsAPI.place(
        w.id,
        edge === 'top' ? { before_item_id: group[0].id } : { after_item_id: group[group.length - 1].id }
      );
    });
  }
  const hasCodeLinks = () => combine().routes.length > 0 || combine().external.length > 0;

  return (
    <div class="flow-detail">
      <void-button variant="ghost" onClick={props.onBack}>← Work Items</void-button>

      <Show when={item.error && !item()}>
        <void-banner color="error">
          <void-banner-description>Failed to load work item {props.itemId}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={!item() && item.loading}>
        <void-skeleton shape="text" />
      </Show>

      <Show when={item() && draft()}>
        <div class="flow-detail-head">
          <span class="flow-muted">{item()!.id}</span>
          <Show when={instance()}>
            <span class="flow-muted">· {instance()!.name}</span>
          </Show>
          <void-badge variant="outline" color={currentStep()?.type === 'gate' ? 'notice' : 'default'} data-testid="current-step">
            {sName(item()!.current_step_id)}
          </void-badge>
          <Show when={currentStep()?.type === 'gate'}>
            <void-badge size="sm" color="notice">gate</void-badge>
          </Show>
          <Show when={iced()}>
            <void-badge size="sm" variant="outline" color="info" data-cue="icebox">icebox</void-badge>
          </Show>
          <Show when={belowCutline()}>
            <void-badge size="sm" variant="outline" color="warning" data-cue="below-cutline" title="Started, but below the active cutline">
              below cutline
            </void-badge>
          </Show>
        </div>

        <Show when={conflict()}>
          <void-banner color="warning" data-testid="conflict">
            <void-banner-title>This item changed since you opened it</void-banner-title>
            <void-banner-description>Someone else saved changes. Reload to get the latest version (your unsaved edits will be discarded).</void-banner-description>
            <void-banner-actions>
              <void-button size="sm" variant="filled" onClick={reload}>Reload</void-button>
            </void-banner-actions>
          </void-banner>
        </Show>
        <Show when={error()}>
          <void-banner color="error">
            <void-banner-description>{error()}</void-banner-description>
          </void-banner>
        </Show>

        <form
          class="flow-form"
          aria-label="Edit work item"
          onSubmit={(e: Event) => {
            e.preventDefault();
            void save();
          }}
        >
          <label class="flow-form-label">
            Title
            <input
              type="text"
              name="title"
              value={draft()!.title}
              disabled={busy()}
              onInput={(e: Event) => update('title', (e.target as HTMLInputElement).value)}
            />
          </label>
          <label class="flow-form-label">
            Description
            <textarea
              name="description"
              rows={6}
              value={draft()!.description}
              disabled={busy()}
              onInput={(e: Event) => update('description', (e.target as HTMLTextAreaElement).value)}
            />
          </label>
          <div class="flow-form-row">
            <label class="flow-form-label">
              Priority
              <select
                name="priority"
                value={draft()!.priority}
                disabled={busy()}
                onChange={(e: Event) => update('priority', (e.target as HTMLSelectElement).value)}
              >
                <For each={PRIORITIES}>{(p) => <option value={p} selected={p === draft()!.priority}>{p}</option>}</For>
              </select>
            </label>
            <label class="flow-form-label">
              Assignee
              <input
                type="text"
                name="assigned_agent_id"
                placeholder="Unassigned"
                value={draft()!.assigned_agent_id}
                disabled={busy()}
                onInput={(e: Event) => update('assigned_agent_id', (e.target as HTMLInputElement).value)}
              />
            </label>
          </div>

          <h3>Fields</h3>
          <FieldEditor
            value={draft()!.fields}
            hints={config().field_hints}
            disabled={busy()}
            onChange={(f) => update('fields', f)}
            onValidityChange={setFieldsValid}
          />

          <void-actions>
            <void-button
              variant="filled"
              data-action="save"
              disabled={busy() || !dirty() || !fieldsValid() || !draft()!.title.trim()}
              onClick={() => void save()}
            >
              {busy() ? 'Saving…' : 'Save'}
            </void-button>
            <void-button
              variant="ghost"
              disabled={busy() || !dirty()}
              onClick={() => {
                setDraft(toDraft(item()!));
                setFieldsValid(true);
              }}
            >
              Discard
            </void-button>
            <Show when={saved() && !dirty()}>
              <span class="flow-muted" role="status">Saved</span>
            </Show>
          </void-actions>
        </form>

        <section class="flow-detail-section" aria-label="Planning">
          <h3>Planning</h3>
          <div class="flow-plan-row">
            <label class="flow-form-label">
              Milestone
              <select
                name="milestone_id"
                data-action="move-milestone"
                disabled={planLocked() || iced()}
                onChange={(e: Event) => void place({ milestone_id: (e.target as HTMLSelectElement).value, bucket: 'backlog' })}
              >
                <option value="" selected={!currentMilestone() || currentMilestone()!.status === 'completed'}>Unassigned</option>
                <For each={openMilestones()}>
                  {(m) => (
                    <option value={m.id} selected={m.id === item()!.milestone_id}>
                      {milestoneLabel(m)}{m.status === 'planned' ? ' (planned)' : ''} · {m.scope_type}
                    </option>
                  )}
                </For>
              </select>
            </label>
            <div class="flow-form-label">
              Rank
              <span class="flow-plan-rank">
                <void-badge size="sm" variant="outline" data-testid="horizon">
                  {iced() ? 'icebox' : currentMilestone() ? `${milestoneLabel(currentMilestone()!)} · ${horizon()}` : 'unassigned'}
                </void-badge>
                <void-button size="sm" variant="outline" data-action="rank-top" disabled={planLocked()} onClick={() => void placeAtEdge('top')}>
                  Top
                </void-button>
                <void-button size="sm" variant="outline" data-action="rank-bottom" disabled={planLocked()} onClick={() => void placeAtEdge('bottom')}>
                  Bottom
                </void-button>
              </span>
            </div>
            <div class="flow-form-label">
              Icebox
              <Show
                when={iced()}
                fallback={
                  <void-button size="sm" variant="outline" data-action="icebox" disabled={planLocked()} onClick={() => void place({ bucket: 'icebox' })}>
                    Move to icebox
                  </void-button>
                }
              >
                <void-button size="sm" variant="filled" color="info" data-action="unicebox" disabled={planLocked()} onClick={() => void place({ bucket: 'backlog' })}>
                  Un-icebox
                </void-button>
              </Show>
            </div>
          </div>
          <Show when={dirty()}>
            <p class="flow-muted">Save or discard your edits before re-planning this item.</p>
          </Show>
        </section>

        <section class="flow-detail-section" aria-label="Workflow actions">
          <h3>Move</h3>
          <Show when={dirty()}>
            <p class="flow-muted">Save or discard your edits before moving this item.</p>
          </Show>
          <Show when={iced() && transitions().some((tr) => isStartTransition(template(), tr))}>
            <void-banner color="info" data-testid="icebox-guard">
              <void-banner-title>This item is in the icebox</void-banner-title>
              <void-banner-description>Un-icebox it before starting work on it.</void-banner-description>
              <void-banner-actions>
                <void-button size="sm" variant="filled" data-action="guard-unicebox" disabled={planLocked()} onClick={() => void place({ bucket: 'backlog' })}>
                  Un-icebox
                </void-button>
              </void-banner-actions>
            </void-banner>
          </Show>
          <input
            type="text"
            class="flow-comment"
            aria-label="Reason or comment"
            placeholder="Reason / comment (optional)"
            value={comment()}
            onInput={(e: Event) => setComment((e.target as HTMLInputElement).value)}
          />
          <Show when={isGate() && approval()}>
            <fieldset class="flow-approval-fields" aria-label="Approval fields" data-testid="approval-fields">
              <legend>Set with approval</legend>
              <For each={wakeFields()}>
                {(f) => (
                  <label class="flow-form-label" data-wake-field={f.at_field}>
                    <span>
                      {f.at_field}{' '}
                      <span class="flow-muted flow-approval-hint">wake time for {f.step.name}</span>
                    </span>
                    <input
                      type="text"
                      name={`approval-${f.at_field}`}
                      placeholder={f.allowsDate ? '2026-12-24 or 2026-12-24T09:00:00Z' : '2026-12-24T09:00:00Z'}
                      value={approval()!.wake[f.at_field] ?? ''}
                      disabled={busy()}
                      aria-invalid={approvalErrors()[f.at_field] ? 'true' : undefined}
                      onInput={(e: Event) => setWake(f.at_field, (e.target as HTMLInputElement).value)}
                    />
                    <span class="field-editor-help">
                      {f.allowsDate
                        ? `RFC 3339 time, or a date (YYYY-MM-DD) to wake at ${f.step.timed_wake!.default_time_utc} UTC. Clear to remove.`
                        : 'RFC 3339 time. Clear to remove.'}
                      <Show when={wakePreview(approval()!.wake[f.at_field])}>
                        {' '}
                        <span data-testid="wake-preview">({wakePreview(approval()!.wake[f.at_field])} local)</span>
                      </Show>
                    </span>
                    <Show when={approvalErrors()[f.at_field]}>
                      <span class="field-editor-error">{approvalErrors()[f.at_field]}</span>
                    </Show>
                  </label>
                )}
              </For>
              <For each={approval()!.adhoc} keyed={false}>
                {(row, i) => (
                  <div class="flow-approval-adhoc" data-adhoc-row={i}>
                    <input
                      type="text"
                      aria-label="Field name"
                      placeholder="field"
                      value={row().key}
                      disabled={busy()}
                      onInput={(e: Event) => setAdhoc(i, { key: (e.target as HTMLInputElement).value })}
                    />
                    <input
                      type="text"
                      aria-label="Field value"
                      placeholder="value (empty removes the field)"
                      value={row().value}
                      disabled={busy()}
                      onInput={(e: Event) => setAdhoc(i, { value: (e.target as HTMLInputElement).value })}
                    />
                    <button type="button" class="field-editor-remove" aria-label="Remove approval field" disabled={busy()} onClick={() => removeAdhoc(i)}>
                      ×
                    </button>
                    <Show when={approvalErrors()[`adhoc:${i}`]}>
                      <span class="field-editor-error">{approvalErrors()[`adhoc:${i}`]}</span>
                    </Show>
                  </div>
                )}
              </For>
              <div>
                <void-button size="sm" variant="ghost" data-action="add-approval-field" disabled={busy()} onClick={addAdhoc}>
                  + Add approval field
                </void-button>
              </div>
            </fieldset>
          </Show>
          <void-actions>
            <Show when={isGate()}>
              <void-button
                variant="filled"
                color="success"
                data-action="approve"
                disabled={busy() || dirty() || !approvalValid()}
                onClick={() => void approve()}
              >
                Approve
              </void-button>
              <void-button
                variant="outline"
                color="error"
                data-action="reject"
                disabled={busy() || dirty()}
                onClick={() => act(() => workItemsAPI.reject(item()!.id, comment()))}
              >
                Reject
              </void-button>
            </Show>
            <For each={transitions()}>
              {(tr) => (
                <void-button
                  variant="outline"
                  data-transition={tr.id}
                  disabled={busy() || dirty() || (requiresReason(template(), tr.id) && !comment().trim()) || (iced() && isStartTransition(template(), tr))}
                  title={iced() && isStartTransition(template(), tr) ? 'Un-icebox this item before starting it' : undefined}
                  onClick={() => act(() => workItemsAPI.transition(item()!.id, tr.id, comment()))}
                >
                  {tr.name || tr.key} → {sName(tr.to_step_id)}
                </void-button>
              )}
            </For>
          </void-actions>
          <Show when={transitions().some((tr) => requiresReason(template(), tr.id)) && !comment().trim()}>
            <p class="flow-muted">Closing without publishing needs a reason.</p>
          </Show>
          <Show when={template() && transitions().length === 0 && currentStep()?.type !== 'gate'}>
            <p class="flow-muted">No outgoing transitions from this step.</p>
          </Show>
        </section>

        <ScheduledWakes
          itemId={item()!.id}
          version={() => `${item()?.updated_at}|${item()?.current_step_id}`}
          stepName={sName}
        />

        <Show when={hasCodeLinks()}>
          <section class="flow-detail-section" aria-label="Code and reviews">
            <h3>Code &amp; Reviews</h3>
            <void-actions class="flow-code-links">
              <Show when={combine().repo}>
                <void-badge size="sm" variant="outline">{combine().repo}</void-badge>
              </Show>
              <For each={combine().routes}>
                {(l) => (
                  <void-button
                    variant="outline"
                    size="sm"
                    data-combine-link={l.kind}
                    data-route={l.route}
                    onClick={() => openCombineRoute(l.route)}
                  >
                    {l.label}
                  </void-button>
                )}
              </For>
              <For each={combine().external}>
                {(l) => (
                  <a href={l.url} target="_blank" rel="noopener noreferrer" data-external-link="github_pr">
                    {l.label} ↗
                  </a>
                )}
              </For>
            </void-actions>
          </section>
        </Show>

        <Show when={allLinks().length > 0}>
          <section class="flow-detail-section" aria-label="External links">
            <h3>Links</h3>
            <ul class="flow-links">
              <For each={allLinks()}>
                {(l) => (
                  <li>
                    <void-badge size="sm" variant="outline">{l.adapter} {l.service_type}</void-badge>{' '}
                    <Show when={l.url} fallback={<span>{l.external_id}</span>}>
                      <a href={l.url} target="_blank" rel="noopener noreferrer">{l.external_id}</a>
                    </Show>
                  </li>
                )}
              </For>
            </ul>
          </section>
        </Show>

        <section class="flow-detail-section" aria-label="Transition history">
          <h3>History</h3>
          <Show when={history.loading && !history()}>
            <void-skeleton shape="text" />
          </Show>
          <Show
            when={(history() ?? []).length > 0}
            fallback={
              <Show when={!history.loading}>
                <p class="flow-muted">No transitions yet.</p>
              </Show>
            }
          >
            <void-rows>
              <For each={history()!}>
                {(entry) => (
                  <void-row>
                    <void-row-text>
                      <span>{sName(entry.from_step_id)} → {sName(entry.to_step_id)}</span>
                      <span class="flow-muted">
                        {entry.triggered_by}
                        {entry.reason ? ` — ${entry.reason}` : ''}
                      </span>
                    </void-row-text>
                    <time class="flow-muted" datetime={entry.timestamp} title={entry.timestamp}>{formatDateTime(entry.timestamp)}</time>
                  </void-row>
                )}
              </For>
            </void-rows>
          </Show>
        </section>
      </Show>
    </div>
  );
}
