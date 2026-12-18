// SPDX-License-Identifier: Apache-2.0
// Create/edit and complete dialogs for milestones.
import { createSignal, For, Show } from 'solid-js';
import { useBusy } from '../lib/busy';
import { errorText } from '../lib/errors';
import { listen } from '../lib/events';
import {
  milestoneLabel,
  suggestKey,
  type CompleteMilestoneBody,
  type CreateMilestoneBody,
  type Milestone,
  type PatchMilestoneBody,
} from '../stores/milestones';

/** yyyy-mm-dd for a date input from an ISO timestamp. */
function dateInput(iso?: string): string {
  return iso ? iso.slice(0, 10) : '';
}

/** RFC 3339 midnight UTC for a yyyy-mm-dd date input. */
function dateToISO(d: string): string | undefined {
  return d ? `${d}T00:00:00Z` : undefined;
}

interface EditProps {
  open: boolean;
  /** Present when editing; absent when creating. */
  milestone?: Milestone | null;
  scopeLabel: string;
  onCreate: (body: Omit<CreateMilestoneBody, 'scope_type' | 'scope_id'>) => Promise<void>;
  onPatch: (id: string, body: PatchMilestoneBody) => Promise<void>;
  onDelete?: (id: string) => Promise<void>;
  onClose: () => void;
}

export function MilestoneEditDialog(props: EditProps) {
  const editing = () => !!props.milestone;
  const [name, setName] = createSignal<string>(() => props.milestone?.name ?? '');
  const [key, setKey] = createSignal<string>(() => props.milestone?.key ?? '');
  const [keyTouched, setKeyTouched] = createSignal(false);
  const [description, setDescription] = createSignal<string>(() => props.milestone?.description ?? '');
  const [target, setTarget] = createSignal<string>(() => dateInput(props.milestone?.target_date));
  const [status, setStatus] = createSignal<'planned' | 'active'>('planned');
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal('');

  useBusy(() => props.open);

  const effectiveKey = () => (keyTouched() || editing() ? key() : suggestKey(name()));
  const valid = () => name().trim() !== '' && /^[a-z0-9][a-z0-9._-]{0,62}$/.test(effectiveKey());

  function close() {
    setError('');
    setKeyTouched(false);
    props.onClose();
  }

  async function submit(e?: Event) {
    e?.preventDefault();
    if (!valid() || busy()) return;
    setBusy(true);
    setError('');
    try {
      const m = props.milestone;
      if (m) {
        const body: PatchMilestoneBody = {};
        if (name().trim() !== m.name) body.name = name().trim();
        if (effectiveKey() !== m.key) body.key = effectiveKey();
        if (description() !== (m.description ?? '')) body.description = description();
        if (target() !== dateInput(m.target_date)) {
          if (target()) body.target_date = dateToISO(target());
          else body.clear_target_date = true;
        }
        await props.onPatch(m.id, body);
      } else {
        await props.onCreate({
          key: effectiveKey(),
          name: name().trim(),
          description: description().trim() || undefined,
          status: status(),
          target_date: dateToISO(target()),
        });
        setName('');
        setKey('');
        setDescription('');
        setTarget('');
        setStatus('planned');
      }
      close();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <void-dialog open={props.open || undefined} size="md" aria-label={editing() ? 'Edit milestone' : 'New milestone'} ref={listen('void-close', close)}>
      <void-dialog-title>{editing() ? 'Edit milestone' : 'New milestone'} — {props.scopeLabel}</void-dialog-title>
      <void-dialog-body>
        <Show when={props.open}>
          <form class="flow-form" onSubmit={submit}>
            <label class="flow-form-label">
              Name
              <input type="text" name="name" required autofocus value={name()} onInput={(e: Event) => setName((e.target as HTMLInputElement).value)} />
            </label>
            <label class="flow-form-label">
              Key
              <input
                type="text"
                name="key"
                value={effectiveKey()}
                onInput={(e: Event) => {
                  setKeyTouched(true);
                  setKey((e.target as HTMLInputElement).value);
                }}
              />
              <span class="flow-muted">Lowercase letters, digits, '.', '_' or '-'.</span>
            </label>
            <label class="flow-form-label">
              Description
              <textarea name="description" rows={3} value={description()} onInput={(e: Event) => setDescription((e.target as HTMLTextAreaElement).value)} />
            </label>
            <div class="flow-form-row">
              <label class="flow-form-label">
                Target date
                <input type="date" name="target_date" value={target()} onInput={(e: Event) => setTarget((e.target as HTMLInputElement).value)} />
              </label>
              <Show when={!editing()}>
                <label class="flow-form-label">
                  Status
                  <select name="status" value={status()} onChange={(e: Event) => setStatus((e.target as HTMLSelectElement).value as 'planned' | 'active')}>
                    <option value="planned">Planned (below the cutline)</option>
                    <option value="active">Active (lowest-ranked)</option>
                  </select>
                </label>
              </Show>
            </div>
            <Show when={error()}>
              <void-banner color="error">
                <void-banner-description>{error()}</void-banner-description>
              </void-banner>
            </Show>
          </form>
        </Show>
      </void-dialog-body>
      <void-dialog-actions>
        <Show when={editing() && props.onDelete}>
          <void-button
            variant="ghost"
            color="error"
            data-action="delete-milestone"
            disabled={busy()}
            onClick={async () => {
              if (!globalThis.confirm?.(`Delete ${props.milestone!.name}? Its items become unassigned.`)) return;
              setBusy(true);
              try {
                await props.onDelete!(props.milestone!.id);
                close();
              } catch (err) {
                setError(errorText(err));
              } finally {
                setBusy(false);
              }
            }}
          >
            Delete
          </void-button>
        </Show>
        <void-button variant="ghost" onClick={close}>Cancel</void-button>
        <void-button variant="filled" data-action="save-milestone" disabled={busy() || !valid()} onClick={() => submit()}>
          {editing() ? 'Save' : 'Create'}
        </void-button>
      </void-dialog-actions>
    </void-dialog>
  );
}

interface CompleteProps {
  open: boolean;
  milestone: Milestone | null;
  /** Other open milestones of the same scope (carry-over destinations). */
  others: Milestone[];
  openItems?: number;
  onComplete: (id: string, body: CompleteMilestoneBody) => Promise<void>;
  onClose: () => void;
}

export function MilestoneCompleteDialog(props: CompleteProps) {
  const [carry, setCarry] = createSignal('');
  const [promote, setPromote] = createSignal<'default' | 'true' | 'false'>('default');
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal('');

  useBusy(() => props.open);

  function close() {
    setCarry('');
    setPromote('default');
    setError('');
    props.onClose();
  }

  async function submit() {
    const m = props.milestone;
    if (!m || busy()) return;
    setBusy(true);
    setError('');
    try {
      const body: CompleteMilestoneBody = {};
      if (carry()) body.carry_over_milestone_id = carry();
      if (promote() !== 'default') body.promote_next = promote() === 'true';
      await props.onComplete(m.id, body);
      close();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <void-dialog open={props.open || undefined} size="md" aria-label="Complete milestone" ref={listen('void-close', close)}>
      <void-dialog-title>Complete {props.milestone ? milestoneLabel(props.milestone) : 'milestone'}</void-dialog-title>
      <void-dialog-body>
        <Show when={props.open && props.milestone}>
          <form class="flow-form" onSubmit={(e: Event) => { e.preventDefault(); void submit(); }}>
            <Show when={props.openItems !== undefined}>
              <p class="flow-muted" data-testid="open-items">
                {props.openItems} open item{props.openItems === 1 ? '' : 's'} will be carried over.
              </p>
            </Show>
            <label class="flow-form-label">
              Carry open items to
              <select name="carry_over_milestone_id" value={carry()} onChange={(e: Event) => setCarry((e.target as HTMLSelectElement).value)}>
                <option value="">Automatic — next active, else first planned, else unassigned</option>
                <For each={props.others}>
                  {(m) => <option value={m.id}>{milestoneLabel(m)}{m.status === 'planned' ? ' (planned)' : ''}</option>}
                </For>
              </select>
            </label>
            <label class="flow-form-label">
              Promote next planned milestone
              <select name="promote_next" value={promote()} onChange={(e: Event) => setPromote((e.target as HTMLSelectElement).value as 'default' | 'true' | 'false')}>
                <option value="default">Only if no active milestone remains</option>
                <option value="true">Always</option>
                <option value="false">Never</option>
              </select>
            </label>
            <Show when={error()}>
              <void-banner color="error">
                <void-banner-description>{error()}</void-banner-description>
              </void-banner>
            </Show>
          </form>
        </Show>
      </void-dialog-body>
      <void-dialog-actions>
        <void-button variant="ghost" onClick={close}>Cancel</void-button>
        <void-button variant="filled" color="success" data-action="confirm-complete" disabled={busy()} onClick={() => void submit()}>
          Complete
        </void-button>
      </void-dialog-actions>
    </void-dialog>
  );
}
