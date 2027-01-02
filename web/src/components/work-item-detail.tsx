// SPDX-License-Identifier: Apache-2.0
// Shared work item detail view (/flow/work-items/<id>). Every workspace view
// opens items here. The head holds the title, the step and the next move, a
// callout says what is in the way, if anything, and the main column reads from the description to
// the activity; metadata sits beside it. Editing, planning and the fields of a
// move open only when asked for.
import { createEffect, createMemo, createSignal, For, onSettled, Show, untrack } from 'solid-js';
import { PriorityLabel } from './priority-label';
import { StepState } from './step-state';
import { BlockDialog } from './block-dialog';
import { FieldEditor } from './primitives/field-editor';
import { ItemID } from './primitives/item-id';
import { isPlainClick, ItemLink } from './primitives/item-link';
import { OverflowMenu, type OverflowAction } from './primitives/overflow-menu';
import { AssigneePicker, usePrincipals } from './assignee-picker';
import { GateSubject, hasGateSubject } from './gate-subject';
import { ItemFields } from './item-fields';
import { Markdown } from './markdown';
import { FlowAPIError } from '../client';
import { errorText } from '../lib/errors';
import { compareRank, isBelowCutlineStarted, isStartTransition, itemHorizon } from '../lib/planning';
import { fetchInstanceMilestones, milestoneLabel } from '../stores/milestones';
import { isBlockMove } from '../lib/blocked-step';
import { useBusy } from '../lib/busy';
import { buildCombineLinks, openCombineRoute } from '../lib/combine-links';
import { diffFields } from '../lib/fields';
import { createGateSubject } from '../lib/gate-subject';
import {
  approvalDraftEdited,
  buildApprovalPatch,
  initialApprovalDraft,
  wakeValueError,
  type AdhocRow,
  type ApprovalDraft,
} from '../lib/approval-fields';
import { formatDateTime } from '../lib/datetime';
import { priorityName } from '../lib/item-columns';
import { ScheduledWakes } from './scheduled-wakes';
import { SharkfinButton, WorkItemActivity } from './work-item-activity';
import { eventValue, listen } from '../lib/events';
import { stepTone, toneColor } from '../lib/step-tone';
import { parseTags } from '../lib/tags';
import { TagList } from './tag-list';
import { createResource } from '../lib/resource';
import { mergeUIConfig, parseUIConfig } from '../lib/ui-config';
import { fetchInstance } from '../stores/instances';
import { assigneeLabel } from '../stores/principals';
import { fetchProject } from '../stores/projects';
import {
  fetchTemplate,
  gateWakeFields,
  isDestructiveTransition,
  outgoingTransitions,
  primaryTransition,
  requiresReason,
  stepName,
  type Transition,
} from '../stores/templates';
import { isWorkerRunning } from '../stores/workers';
import {
  PRIORITIES,
  workItemPath,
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
  /** Link target of the "Work Items" breadcrumb. */
  backHref?: string;
  /** Text of that breadcrumb (default "Work Items"). */
  backLabel?: string;
  onChanged?: (item: WorkItem) => void;
  /** Link target of the item's board. */
  boardHref?: (instanceId: string) => string;
  onOpenBoard?: (instanceId: string) => void;
  /** Link target of another item, such as a blocker. */
  itemHref?: (id: string) => string;
  onOpenItem?: (id: string) => void;
}

/** What stands in an item's way or is at work on it; the first line under its title. */
interface Callout {
  kind: 'approval' | 'blocked' | 'worker';
  title: string;
  color: 'notice' | 'warning' | 'info';
}

/** Blockers named in the callout; the rest are counted. */
const BLOCKERS_SHOWN = 5;

/** Label column of the lists in the narrow side column. */
const SIDE_LABELS = { '--void-description-list-label-width': '8rem' };

/** How often an open item is checked for changes made elsewhere. */
const REFRESH_MS = 15_000;

/** The move being prepared: its reason or approval fields are open. */
type Move = { kind: 'approve' } | { kind: 'reject' } | { kind: 'transition'; tr: Transition };

interface Draft {
  title: string;
  description: string;
  priority: string;
  /** As typed: separated by commas. */
  tags: string;
  assigned_agent_id: string;
  fields: Record<string, unknown>;
}

function toDraft(w: WorkItem): Draft {
  return {
    title: w.title ?? '',
    description: w.description ?? '',
    priority: w.priority || 'normal',
    tags: (w.tags ?? []).join(', '),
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
  const tags = parseTags(d.tags);
  if (tags.join() !== (w.tags ?? []).join()) body.tags = tags;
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
  const [project] = createResource(
    () => instance()?.project_id,
    (id) => fetchProject(id).catch(() => undefined)
  );
  const [milestones] = createResource(() => instance() ?? undefined, (inst) => fetchInstanceMilestones(inst));

  const [workerRunning, { refetch: refetchWorker }] = createResource(
    () => item() && { id: item()!.id, v: item()!.updated_at },
    (src) => isWorkerRunning(src.id)
  );
  const blockers = createMemo(() => item()?.blocked_by ?? [], { equals: (a, b) => a?.join() === b.join() });
  // Titles are a courtesy: a blocker the caller may not read keeps its ID.
  const [blockerTitles] = createResource(
    () => blockers().length > 0 && blockers().slice(0, BLOCKERS_SHOWN),
    async (ids) =>
      new Map(await Promise.all(ids.map(async (id) => [id, (await workItemsAPI.get(id).catch(() => undefined))?.title || id] as const)))
  );

  const principals = usePrincipals();
  const config = createMemo(() => mergeUIConfig(parseUIConfig(instance()?.ui_config), parseUIConfig(template()?.ui_config)));

  const currentStep = () => template()?.steps?.find((s) => s.id === item()?.current_step_id);
  // Unknown (a list's copy of the item) until the item itself has loaded;
  // servers before can_write do not say, and then refuse what is not allowed.
  const canWrite = () => item()?.can_write ?? (!!item() && !item.loading);
  const canComment = () => item()?.can_comment ?? canWrite();

  const [editing, setEditing] = createSignal(false);
  const [confirmDiscard, setConfirmDiscard] = createSignal(false);
  const [planning, setPlanning] = createSignal(false);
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
    return editing() && w && d ? buildPatch(w, d) : null;
  });
  const dirty = () => patchBody() !== null;

  const [fieldsValid, setFieldsValid] = createSignal(true);
  // Unparseable field text is not part of the draft yet, so `dirty` misses it.
  const unsaved = () => editing() && (dirty() || !fieldsValid());
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal('');
  const [conflict, setConflict] = createSignal(false);
  const [saved, setSaved] = createSignal(false);
  const [comment, setComment] = createSignal('');
  const [move, setMove] = createSignal<Move | null>(null);
  const [noteOpen, setNoteOpen] = createSignal(false);

  // Inline gate approval fields (timed-wake times and ad-hoc fields).
  const isGate = () => currentStep()?.type === 'gate';
  const wakeFields = createMemo(() => (isGate() ? gateWakeFields(template(), item()?.current_step_id ?? '') : []));
  const [approval, setApproval] = createSignal<ApprovalDraft | null>(null);
  let approvalTouched = false;
  function resetApproval() {
    approvalTouched = false;
    const w = untrack(item);
    setApproval(w && untrack(isGate) ? initialApprovalDraft(w.fields, untrack(wakeFields).map((f) => f.at_field)) : null);
  }
  const gateKey = createMemo(() => `${item()?.id}|${item()?.current_step_id}|${isGate()}|${wakeFields().map((f) => f.at_field).join(',')}`);
  let lastGate = '';
  createEffect(
    () => ({ gate: gateKey(), version: version() }),
    ({ gate }) => {
      // Typed approval fields outlive a change made elsewhere, but not the gate.
      if (gate === lastGate && approvalTouched) return;
      lastGate = gate;
      resetApproval();
    }
  );
  // A move prepared for one step does not apply to the next; its text is kept.
  createEffect(
    () => `${item()?.id}|${item()?.current_step_id}`,
    () => {
      setMove(null);
      setNoteOpen(untrack(comment).trim() !== '');
    }
  );
  const gate = createGateSubject(() => {
    const w = item();
    if (!w || !isGate()) return undefined;
    return { itemId: w.id, stepId: w.current_step_id, version: w.updated_at, needsSubject: !!currentStep()?.approval?.subject };
  });
  // An approval prepared for another subject starts over; its text is kept.
  createEffect(gate.changed, (changed) => {
    if (!changed || untrack(move)?.kind !== 'approve') return;
    setMove(null);
    setNoteOpen(untrack(comment).trim() !== '');
  });
  createEffect(
    () => props.itemId,
    () => {
      setEditing(false);
      setConfirmDiscard(false);
      setPlanning(false);
      setComment('');
      setConflict(false);
      setError('');
      setSaved(false);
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
    approvalTouched = true;
    setApproval((d) => (d ? { ...d, wake: { ...d.wake, [field]: value } } : d));
  }
  function setAdhoc(i: number, row: Partial<AdhocRow>) {
    approvalTouched = true;
    setApproval((d) => (d ? { ...d, adhoc: d.adhoc.map((r, j) => (j === i ? { ...r, ...row } : r)) } : d));
  }
  function addAdhoc() {
    approvalTouched = true;
    setApproval((d) => (d ? { ...d, adhoc: [...d.adhoc, { key: '', value: '' }] } : d));
  }
  function removeAdhoc(i: number) {
    approvalTouched = true;
    setApproval((d) => (d ? { ...d, adhoc: d.adhoc.filter((_, j) => j !== i) } : d));
  }
  function approve() {
    const w = item()!;
    const d = approval();
    const patch = d ? buildApprovalPatch(w.fields, d) : {};
    const digest = gate.subject()?.digest;
    return act(
      () => workItemsAPI.approve(w.id, comment(), patch, digest),
      async (err) => err instanceof FlowAPIError && err.status === 409 && (await gate.reload(digest))
    );
  }

  useBusy(() => unsaved() || busy() || comment().trim() !== '' || approvalEdited());

  function update<K extends keyof Draft>(key: K, value: Draft[K]) {
    setSaved(false);
    setDraft((d) => (d ? { ...d, [key]: value } : d));
  }

  /** Takes the server's answer to a change; only GET says these two. */
  function accept(answer: WorkItem) {
    const prev = item();
    const next = { ...answer, can_write: answer.can_write ?? prev?.can_write, can_comment: answer.can_comment ?? prev?.can_comment, sharkfin: answer.sharkfin ?? prev?.sharkfin };
    setItem(next);
    setDraft(toDraft(next));
    props.onChanged?.(next);
  }

  let head: HTMLElement | undefined;
  let main: HTMLElement | undefined;
  /** Moves focus once what was asked for has replaced what was there. */
  function focusIn(root: () => HTMLElement | undefined, selector: string) {
    setTimeout(() => {
      const el = root()?.querySelector<HTMLElement>(selector);
      // <void-input> is not focusable itself; its native control is.
      (el?.querySelector<HTMLElement>('input, button') ?? el)?.focus();
    });
  }

  function startEdit() {
    setDraft(toDraft(item()!));
    setFieldsValid(true);
    setSaved(false);
    setError('');
    setEditing(true);
    focusIn(() => main, 'void-input[name="title"]');
  }

  function stopEdit() {
    setConfirmDiscard(false);
    setEditing(false);
    setFieldsValid(true);
    setConflict(false);
    setError('');
    focusIn(() => head, '[data-action="more"]');
    void refresh();
  }

  function cancelEdit() {
    if (unsaved()) setConfirmDiscard(true);
    else stopEdit();
  }

  /**
   * Looks for changes made elsewhere. While reading they simply show; while
   * editing the form stays and the conflict warning appears.
   */
  async function refresh() {
    const before = untrack(item);
    if (!before || untrack(busy) || document.visibilityState === 'hidden') return;
    const fresh = await workItemsAPI.get(before.id).catch(() => undefined);
    void refetchWorker();
    // Superseded meanwhile by an action here, or by another item.
    if (!fresh || untrack(busy) || untrack(item) !== before || before.id !== untrack(() => props.itemId)) return;
    if (untrack(editing)) {
      if (fresh.updated_at !== before.updated_at) setConflict(true);
    } else if (JSON.stringify(fresh) !== JSON.stringify(before)) {
      setItem(fresh);
    }
  }
  onSettled(() => {
    const check = () => void refresh();
    const timer = setInterval(check, REFRESH_MS);
    window.addEventListener('focus', check);
    document.addEventListener('visibilitychange', check);
    return () => {
      clearInterval(timer);
      window.removeEventListener('focus', check);
      document.removeEventListener('visibilitychange', check);
    };
  });

  async function save() {
    const w = item();
    const body = patchBody();
    if (!w || !body || !fieldsValid() || !draft()!.title.trim()) return;
    setBusy(true);
    setError('');
    setConflict(false);
    try {
      accept(await workItemsAPI.patch(w.id, body));
      setEditing(false);
      setSaved(true);
      focusIn(() => head, '[data-action="more"]');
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

  /** Runs a change and reports whether it was made. `explained` tells whether a refusal already shows elsewhere. */
  async function act(fn: () => Promise<WorkItem>, explained?: (err: unknown) => Promise<boolean>) {
    let failed = false;
    setBusy(true);
    setError('');
    try {
      accept(await fn());
      closeMove();
    } catch (err) {
      if (!(await explained?.(err))) setError(errorText(err));
      failed = true;
    } finally {
      setBusy(false);
    }
    // It may have been refused because the item has moved on.
    if (failed) void refresh();
    return !failed;
  }

  function openItem(id: string) {
    if (props.onOpenItem) props.onOpenItem(id);
    else window.location.assign(props.itemHref?.(id) ?? workItemPath(id));
  }

  function closeMove() {
    setMove(null);
    setNoteOpen(false);
    setComment('');
    resetApproval();
  }

  /** Opens the fields of a move, or of a note, under the head. */
  function prepare(next: Move | 'note') {
    if (next === 'note') setNoteOpen(true);
    else setMove(next);
    focusIn(() => panel, 'void-input');
  }
  let panel: HTMLElement | undefined;

  /** The move that blocks the item, while it asks what the item waits for. */
  const [block, setBlock] = createSignal<Transition | null>(null);
  const [blockedOn, setBlockedOn] = createSignal('');
  function closeBlock() {
    setBlock(null);
    setBlockedOn('');
  }
  async function confirmBlock() {
    const tr = block();
    if (!tr) return;
    if (await act(() => workItemsAPI.transition(item()!.id, tr.id, blockedOn().trim()))) closeBlock();
  }

  const reasonNeeded = (tr: Transition) => requiresReason(template(), tr.id);
  const transition = (tr: Transition) => act(() => workItemsAPI.transition(item()!.id, tr.id, comment()));
  function startApprove() {
    gate.acknowledge();
    prepare({ kind: 'approve' });
  }
  /** Moves the item now, or first asks for the reason the move needs. */
  function choose(tr: Transition) {
    if (isBlockMove(tr)) {
      setError('');
      setBlock(tr);
    } else if (reasonNeeded(tr)) prepare({ kind: 'transition', tr });
    else void transition(tr);
  }
  function confirmMove() {
    const m = move();
    if (!m) return;
    if (m.kind === 'approve') void approve();
    else if (m.kind === 'reject') void act(() => workItemsAPI.reject(item()!.id, comment()));
    else void transition(m.tr);
  }
  const moveReady = () => {
    const m = move();
    if (!m || busy() || unsaved()) return false;
    if (m.kind === 'approve') return approvalValid() && gate.ready();
    return !needsReason() || comment().trim() !== '';
  };
  const needsReason = () => {
    const m = move();
    return m?.kind === 'transition' && reasonNeeded(m.tr);
  };
  const moveLabel = () => {
    const m = move();
    return !m ? '' : m.kind === 'approve' ? 'Approve' : m.kind === 'reject' ? 'Reject' : m.tr.name || m.tr.key;
  };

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
  const planLocked = () => busy() || unsaved();
  const milestoneText = () => {
    if (iced()) return 'None (icebox)';
    const m = currentMilestone();
    return m ? milestoneLabel(m) : item()?.milestone_id || 'None';
  };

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
  // The head's controls: the one or two that matter now, the others in the menu.
  const primary = createMemo(() => (isGate() ? undefined : primaryTransition(template(), item()?.current_step_id ?? '')));
  const guarded = (tr: Transition) => iced() && isStartTransition(template(), tr);
  const moreActions = createMemo((): OverflowAction[] => {
    const locked = planLocked();
    const out: OverflowAction[] = transitions()
      .filter((tr) => tr.id !== primary()?.id)
      .map((tr) => ({
        id: 'transition',
        transition: tr.id,
        label: isBlockMove(tr) ? `${tr.name || tr.key}…` : `${tr.name || tr.key} → ${sName(tr.to_step_id)}`,
        disabled: locked || guarded(tr),
        title: guarded(tr) ? 'Un-icebox this item before starting it' : undefined,
        destructive: isDestructiveTransition(template(), tr),
        onSelect: () => choose(tr),
      }));
    if (transitions().length > 0) out.push({ id: 'add-note', label: 'Add a note', disabled: locked || noteOpen(), onSelect: () => prepare('note') });
    out.push({ id: 'edit', label: 'Edit details', disabled: busy() || editing(), onSelect: startEdit });
    return out;
  });

  // Only while something is waiting: the badge names the step, the button the next move.
  const callout = createMemo((): Callout | undefined => {
    const w = item();
    if (!w || !template()) return undefined;
    if (isGate()) {
      const mine = canWrite() && gate.canApprove();
      return { kind: 'approval', title: mine ? 'Needs your approval' : 'Waiting for approval', color: mine ? 'notice' : 'info' };
    }
    const n = blockers().length;
    if (n > 0) return { kind: 'blocked', title: `Blocked by ${n} open ${n === 1 ? 'item' : 'items'}`, color: 'warning' };
    return workerRunning() ? { kind: 'worker', title: 'Worker running', color: 'info' } : undefined;
  });

  const hasCodeLinks = () => combine().routes.length > 0 || combine().external.length > 0;

  return (
    <>
      <void-page-head ref={(el: HTMLElement) => (head = el)}>
        <void-breadcrumbs landmark="none" aria-label="Breadcrumb">
          <void-breadcrumbs-list>
            <void-breadcrumbs-item>
              <a
                href={props.backHref ?? '/flow/work-items'}
                data-action="back"
                onClick={(e: MouseEvent) => {
                  if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
                  e.preventDefault();
                  props.onBack();
                }}
              >
                {props.backLabel ?? 'Work Items'}
              </a>
            </void-breadcrumbs-item>
            <void-breadcrumbs-item aria-current="page"><ItemID id={props.itemId} /></void-breadcrumbs-item>
          </void-breadcrumbs-list>
        </void-breadcrumbs>
        <h1>{item()?.title || props.itemId}</h1>
        <Show when={item()}>
          <p>
            <StepState template={template()} stepId={item()!.current_step_id} data-testid="current-step" />
            <Show when={currentStep()?.type === 'gate'}>
              {' '}
              <void-badge size="sm" color="notice">gate</void-badge>
            </Show>
            <Show when={iced()}>
              {' '}
              <void-badge size="sm" variant="outline" color="info" data-cue="icebox">icebox</void-badge>
            </Show>
            <Show when={item()!.sharkfin}>
              {' '}
              <SharkfinButton link={item()!.sharkfin} />
            </Show>
            <Show when={belowCutline()}>
              {' '}
              <void-badge size="sm" variant="outline" color="warning" data-cue="below-cutline" title="Started, but below the active cutline">
                below cutline
              </void-badge>
            </Show>
          </p>
        </Show>
        <Show when={item() && draft() && (canWrite() || saved())}>
          <void-actions data-testid="head-actions">
            <Show when={saved()}>
              <void-state color="success" role="status">Saved</void-state>
            </Show>
            <Show when={canWrite() && !move()}>
              <Show when={isGate() && (gate.canApprove() || gate.missing())}>
                <void-button variant="filled" data-action="approve" disabled={planLocked() || !gate.ready()} onClick={startApprove}>
                  Approve
                </void-button>
              </Show>
              <Show when={isGate() && gate.canReject()}>
                <void-button variant="outline" color="error" data-action="reject" disabled={planLocked()} onClick={() => prepare({ kind: 'reject' })}>
                  Reject
                </void-button>
              </Show>
              <Show when={primary()}>
                {(tr) => (
                  <void-button
                    variant="filled"
                    data-transition={tr().id}
                    disabled={planLocked() || guarded(tr())}
                    title={guarded(tr()) ? 'Un-icebox this item before starting it' : `${tr().name || tr().key} → ${sName(tr().to_step_id)}`}
                    onClick={() => choose(tr())}
                  >
                    {tr().name || tr().key}
                  </void-button>
                )}
              </Show>
              <OverflowMenu actions={moreActions()} />
            </Show>
          </void-actions>
        </Show>
      </void-page-head>

      <Show when={item.error && !item()}>
        <void-banner color="error">
          <void-banner-description>Failed to load work item {props.itemId}</void-banner-description>
        </void-banner>
      </Show>
      <Show when={!item() && item.loading}>
        <void-skeleton shape="text" />
      </Show>

      <Show when={item() && draft()}>
        <Show when={conflict()}>
          <void-banner color="warning" data-testid="conflict">
            <void-banner-title>This item changed since you opened it</void-banner-title>
            <void-banner-description>Someone else saved changes. Reload to get the latest version (your unsaved edits will be discarded).</void-banner-description>
            <void-banner-actions>
              <void-button size="sm" variant="filled" onClick={reload}>Reload</void-button>
            </void-banner-actions>
          </void-banner>
        </Show>
        <Show when={error() && !block()}>
          <void-banner color="error">
            <void-banner-description>{error()}</void-banner-description>
          </void-banner>
        </Show>

        <Show when={callout()}>
          {(c) => (
            <void-banner color={c().color} role="status" data-testid="callout" data-callout={c().kind}>
              <void-banner-title>{c().title}</void-banner-title>
              <Show when={c().kind === 'blocked'}>
                <void-banner-description>
                  <For each={blockers().slice(0, BLOCKERS_SHOWN)}>
                    {(id, i) => (
                      <>
                        {i() > 0 ? ', ' : ''}
                        <ItemLink href={props.itemHref?.(id) ?? workItemPath(id)} onOpen={() => openItem(id)}>
                          {blockerTitles()?.get(id) ?? id}
                        </ItemLink>
                      </>
                    )}
                  </For>
                  {blockers().length > BLOCKERS_SHOWN ? ` +${blockers().length - BLOCKERS_SHOWN}` : ''}
                </void-banner-description>
              </Show>
            </void-banner>
          )}
        </Show>
        <Show when={canWrite()}>
          <Show when={unsaved()}>
            <p data-void-type="caption">Save or discard your edits before moving this item.</p>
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
          <Show when={move() || noteOpen()}>
            <void-stack gap="inside" role="group" aria-label={moveLabel() || 'Note'} data-testid="move-panel" ref={(el: HTMLElement) => (panel = el)}>
              <void-field
                label={move() ? `${moveLabel()}: reason or comment` : 'Note for the next move'}
                required={needsReason() || undefined}
              >
                <void-input
                  data-action="comment"
                  placeholder={needsReason() ? undefined : 'Optional'}
                  value={comment()}
                  disabled={busy()}
                  ref={listen('void-input', (e: Event) => setComment(eventValue(e)))}
                ></void-input>
                <Show when={needsReason() && !comment().trim()}>
                  <void-field-helper>Closing without publishing needs a reason.</void-field-helper>
                </Show>
              </void-field>
              <Show when={move()?.kind === 'approve' && approval()}>
                <void-card variant="bordered" role="group" aria-label="Approval fields" data-testid="approval-fields">
                  <void-card-header>
                    <void-card-title>Set with approval</void-card-title>
                  </void-card-header>
                  <void-card-body>
                    <void-stack gap="inside">
                      <Show when={wakeFields().length === 0 && approval()!.adhoc.length === 0}>
                        <span data-void-type="caption">No fields are set with this approval.</span>
                      </Show>
                      <For each={wakeFields()}>
                        {(f) => (
                          <void-field
                            data-wake-field={f.at_field}
                            label={`${f.at_field} (wake time for ${f.step.name})`}
                            error={approvalErrors()[f.at_field] || undefined}
                          >
                            <void-input
                              name={`approval-${f.at_field}`}
                              placeholder={f.allowsDate ? '2026-12-24 or 2026-12-24T09:00:00Z' : '2026-12-24T09:00:00Z'}
                              value={approval()!.wake[f.at_field] ?? ''}
                              disabled={busy()}
                              ref={listen('void-input', (e: Event) => setWake(f.at_field, eventValue(e)))}
                            ></void-input>
                            <void-field-helper>
                              {(f.allowsDate
                                ? `RFC 3339 time, or a date (YYYY-MM-DD) to wake at ${f.step.timed_wake!.default_time_utc} UTC. Clear to remove.`
                                : 'RFC 3339 time. Clear to remove.') +
                                (wakePreview(approval()!.wake[f.at_field]) ? ` (${wakePreview(approval()!.wake[f.at_field])} local)` : '')}
                            </void-field-helper>
                          </void-field>
                        )}
                      </For>
                      <For each={approval()!.adhoc} keyed={false}>
                        {(row, i) => (
                          <void-stack gap="tight" data-adhoc-row={i}>
                            <void-split>
                              <void-field label="Field name" error={approvalErrors()[`adhoc:${i}`] || undefined}>
                                <void-input
                                  name="approval-field-name"
                                  placeholder="field"
                                  value={row().key}
                                  disabled={busy()}
                                  ref={listen('void-input', (e: Event) => setAdhoc(i, { key: eventValue(e) }))}
                                ></void-input>
                              </void-field>
                              <void-field label="Field value">
                                <void-input
                                  name="approval-field-value"
                                  placeholder="value"
                                  value={row().value}
                                  disabled={busy()}
                                  ref={listen('void-input', (e: Event) => setAdhoc(i, { value: eventValue(e) }))}
                                ></void-input>
                                <void-field-helper>Empty removes the field.</void-field-helper>
                              </void-field>
                            </void-split>
                            <void-actions justify="end">
                              <void-button
                                size="sm"
                                variant="outline"
                                color="error"
                                data-action="remove-approval-field"
                                aria-label="Remove approval field"
                                disabled={busy()}
                                onClick={() => removeAdhoc(i)}
                              >
                                Remove
                              </void-button>
                            </void-actions>
                          </void-stack>
                        )}
                      </For>
                    </void-stack>
                  </void-card-body>
                  <void-card-footer>
                    <void-actions>
                      <void-button size="sm" variant="outline" data-action="add-approval-field" disabled={busy()} onClick={addAdhoc}>
                        + Add approval field
                      </void-button>
                    </void-actions>
                  </void-card-footer>
                </void-card>
              </Show>
              <Show when={move()}>
                <void-actions>
                  <void-button
                    variant="filled"
                    color={move()!.kind === 'reject' ? 'error' : undefined}
                    data-action="confirm-move"
                    disabled={!moveReady()}
                    onClick={confirmMove}
                  >
                    {moveLabel()}
                  </void-button>
                  <void-button variant="outline" data-action="cancel-move" disabled={busy()} onClick={closeMove}>
                    Cancel
                  </void-button>
                </void-actions>
              </Show>
            </void-stack>
          </Show>
        </Show>
        <void-dialog size="sm" open={confirmDiscard() || undefined} ref={listen('void-close', () => setConfirmDiscard(false))}>
          <void-dialog-title>Discard your changes?</void-dialog-title>
          <void-dialog-description>Your unsaved edits to this item will be lost.</void-dialog-description>
          <void-dialog-actions>
            <void-button variant="ghost" data-action="keep-editing" onClick={() => setConfirmDiscard(false)}>Keep editing</void-button>
            <void-button variant="filled" color="error" data-action="discard-edits" onClick={stopEdit}>Discard changes</void-button>
          </void-dialog-actions>
        </void-dialog>
        <BlockDialog open={!!block()} reason={blockedOn()} busy={busy()} error={error()} onReason={setBlockedOn} onBlock={() => void confirmBlock()} onCancel={closeBlock} />

        <Show when={hasGateSubject(gate)}>
          <void-section divided aria-label="Approval subject">
            <void-section-head>
              <h2>What this gate approves</h2>
            </void-section-head>
            <GateSubject state={gate} />
          </void-section>
        </Show>

        <void-split ratio="2:1">
          <void-stack gap="group" ref={(el: HTMLElement) => (main = el)}>
            <Show
              when={editing()}
              fallback={
                <>
                  <void-section aria-label="What needs to be done">
                    <void-section-head>
                      <h2>What needs to be done</h2>
                    </void-section-head>
                    <Show when={item()!.description?.trim()} fallback={<span data-void-type="caption" data-testid="no-description">No description yet.</span>}>
                      <div data-testid="description">
                        <Markdown text={item()!.description} />
                      </div>
                    </Show>
                  </void-section>
                  <ItemFields part="long" fields={item()!.fields} hints={config().field_hints} directory={principals()} />
                </>
              }
            >
              <void-section aria-label="Edit">
                <void-section-head>
                  <h2>Edit</h2>
                </void-section-head>
                <form
                  aria-label="Edit work item"
                  onSubmit={(e: Event) => {
                    e.preventDefault();
                    void save();
                  }}
                >
                  <void-stack gap="stack">
                    <void-field label="Title" required>
                      <void-input
                        name="title"
                        required
                        value={draft()!.title}
                        disabled={busy()}
                        ref={listen('void-input', (e: Event) => update('title', eventValue(e)))}
                      ></void-input>
                    </void-field>
                    <void-field label="Description">
                      <void-textarea
                        name="description"
                        rows={6}
                        autosize
                        value={draft()!.description}
                        disabled={busy()}
                        ref={listen('void-input', (e: Event) => update('description', eventValue(e)))}
                      ></void-textarea>
                    </void-field>
                    <void-split>
                      <void-field label="Priority">
                        <void-select>
                          <select
                            name="priority"
                            value={draft()!.priority}
                            disabled={busy()}
                            onChange={(e: Event) => update('priority', (e.target as HTMLSelectElement).value)}
                          >
                            <For each={PRIORITIES}>{(p) => <option value={p} selected={p === draft()!.priority}>{priorityName(p)}</option>}</For>
                          </select>
                        </void-select>
                      </void-field>
                      <void-field label="Assignee">
                        <AssigneePicker
                          value={draft()!.assigned_agent_id}
                          directory={principals()}
                          disabled={busy()}
                          onChange={(v) => update('assigned_agent_id', v)}
                        />
                      </void-field>
                    </void-split>
                    <void-field label="Tags">
                      <void-input
                        name="tags"
                        value={draft()!.tags}
                        disabled={busy()}
                        ref={listen('void-input', (e: Event) => update('tags', eventValue(e)))}
                      ></void-input>
                      <void-field-helper>Up to 10, separated by commas: letters, digits and hyphens</void-field-helper>
                    </void-field>

                    <void-section>
                      <void-section-head>
                        <h3>Fields</h3>
                      </void-section-head>
                      <FieldEditor
                        value={draft()!.fields}
                        hints={config().field_hints}
                        disabled={busy()}
                        onChange={(f) => update('fields', f)}
                        onValidityChange={setFieldsValid}
                      />
                    </void-section>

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
                        variant="outline"
                        data-action="cancel-edit-item"
                        disabled={busy()}
                        onClick={cancelEdit}
                      >
                        Cancel
                      </void-button>
                    </void-actions>
                  </void-stack>
                </form>
              </void-section>
            </Show>
            <void-section aria-label="Media and activity">
              <WorkItemActivity
                itemId={item()!.id}
                instanceId={item()!.instance_id}
                version={`${item()!.updated_at}|${item()!.current_step_id}`}
                directory={principals()}
                stepName={sName}
                stepColor={(id) => toneColor(stepTone(template(), id))}
                readOnly={!canComment()}
                keepFiles={!canWrite()}
              />
            </void-section>
          </void-stack>

          <void-stack gap="group" role="complementary" aria-label="Details">
            <Show when={!editing()}>
              <void-section aria-label="Details">
                <void-section-head>
                  <h2>Details</h2>
                </void-section-head>
                <void-description-list justify="start" style={SIDE_LABELS} data-testid="summary">
                  <dl>
                    <div>
                      <dt>Priority</dt>
                      <dd>
                        <PriorityLabel priority={item()!.priority || 'normal'} />
                      </dd>
                    </div>
                    <div>
                      <dt>Assignee</dt>
                      <dd>{assigneeLabel(principals()?.principals, item()!.assigned_agent_id)}</dd>
                    </div>
                    <div>
                      <dt>Milestone</dt>
                      <dd>{milestoneText()}</dd>
                    </div>
                    <div>
                      <dt>Board</dt>
                      <dd>
                        <Show when={instance()} fallback={item()!.instance_id}>
                          <a
                            href={props.boardHref?.(instance()!.id) ?? `/flow/work-items?view=board&instance_id=${encodeURIComponent(instance()!.id)}`}
                            data-action="open-board"
                            onClick={(e: MouseEvent) => {
                              if (!props.onOpenBoard || !isPlainClick(e)) return;
                              e.preventDefault();
                              props.onOpenBoard(instance()!.id);
                            }}
                          >
                            {instance()!.name}
                          </a>
                        </Show>
                      </dd>
                    </div>
                    <Show when={instance()?.project_id}>
                      <div>
                        <dt>Project</dt>
                        <dd>{project()?.name || instance()!.project_id}</dd>
                      </div>
                    </Show>
                    <div>
                      <dt>Tags</dt>
                      <dd>
                        <Show when={item()!.tags?.length} fallback="None">
                          <void-actions>
                            <TagList tags={item()!.tags} />
                          </void-actions>
                        </Show>
                      </dd>
                    </div>
                    <div>
                      <dt>Updated</dt>
                      <dd>
                        <time datetime={item()!.updated_at} title={item()!.updated_at}>{formatDateTime(item()!.updated_at)}</time>
                      </dd>
                    </div>
                  </dl>
                </void-description-list>
              </void-section>
              <ItemFields part="short" fields={item()!.fields} hints={config().field_hints} directory={principals()} />
            </Show>

            <Show when={hasCodeLinks()}>
              <void-section aria-label="Code and reviews">
                <void-section-head>
                  <h2>Code &amp; Reviews</h2>
                  <Show when={combine().repo}>
                    <void-badge size="sm" variant="outline">{combine().repo}</void-badge>
                  </Show>
                </void-section-head>
                <void-stack gap="tight" style={{ 'justify-items': 'start', 'align-items': 'flex-start' }}>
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
                      <void-button variant="outline" size="sm">
                        <a href={l.url} target="_blank" rel="noopener noreferrer" data-external-link="github_pr">
                          {l.label} ↗
                        </a>
                      </void-button>
                    )}
                  </For>
                </void-stack>
              </void-section>
            </Show>

            <Show when={allLinks().length > 0}>
              <void-section aria-label="External links">
                <void-section-head>
                  <h2>Links</h2>
                </void-section-head>
                <void-rows>
                  <For each={allLinks()}>
                    {(l) => (
                      <void-row>
                        <Show when={l.url} fallback={<span>{l.external_id}</span>}>
                          <a href={l.url} target="_blank" rel="noopener noreferrer">{l.external_id}</a>
                        </Show>
                        <void-badge size="sm" variant="outline">{l.adapter} {l.service_type}</void-badge>
                      </void-row>
                    )}
                  </For>
                </void-rows>
              </void-section>
            </Show>

            <void-section aria-label="Planning">
              <void-section-head>
                <h2>Planning</h2>
                <Show when={planning() && unsaved()}>
                  <p>Save or discard your edits before re-planning this item.</p>
                </Show>
                <Show when={canWrite()}>
                  <void-actions>
                    <void-button size="sm" variant="outline" data-action="plan" aria-expanded={planning() ? 'true' : 'false'} onClick={() => setPlanning((p) => !p)}>
                      {planning() ? 'Done' : 'Plan'}
                    </void-button>
                  </void-actions>
                </Show>
              </void-section-head>
              <void-description-list justify="start" style={SIDE_LABELS}>
                <dl>
                  <div>
                    <dt>Stack</dt>
                    <dd data-testid="horizon">{horizon()}</dd>
                  </div>
                  <Show when={item()!.rank !== undefined}>
                    <div>
                      <dt>Rank</dt>
                      <dd title="Order within its group; lower comes first">{item()!.rank}</dd>
                    </div>
                  </Show>
                </dl>
              </void-description-list>
              <Show when={planning() && canWrite()}>
                  <void-field label="Milestone">
                    <void-select>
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
                    </void-select>
                  </void-field>
                <void-actions>
                  <void-button size="sm" variant="outline" data-action="rank-top" disabled={planLocked()} onClick={() => void placeAtEdge('top')}>
                    Move to top
                  </void-button>
                  <void-button size="sm" variant="outline" data-action="rank-bottom" disabled={planLocked()} onClick={() => void placeAtEdge('bottom')}>
                    Move to bottom
                  </void-button>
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
                </void-actions>
              </Show>
            </void-section>

            <ScheduledWakes
              itemId={item()!.id}
              version={() => `${item()?.updated_at}|${item()?.current_step_id}`}
              stepName={sName}
              readOnly={!canWrite()}
            />
          </void-stack>
        </void-split>
      </Show>
    </>
  );
}
