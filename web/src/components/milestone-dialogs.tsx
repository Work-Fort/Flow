// SPDX-License-Identifier: Apache-2.0
// Create/edit, complete and link dialogs for milestones.
import { createMemo, createSignal, For, Show } from 'solid-js';
import { useBusy } from '../lib/busy';
import { errorText } from '../lib/errors';
import { eventValue, listen } from '../lib/events';
import { createResource } from '../lib/resource';
import {
  milestoneLabel,
  milestonesAPI,
  sortMilestones,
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
          <form onSubmit={submit}>
            <void-stack gap="stack">
              <void-field label="Name" required>
                <void-input name="name" required autofocus value={name()} ref={listen('void-input', (e: Event) => setName(eventValue(e)))}></void-input>
              </void-field>
              <void-field label="Key">
                <void-input
                  name="key"
                  value={effectiveKey()}
                  ref={listen('void-input', (e: Event) => {
                    setKeyTouched(true);
                    setKey(eventValue(e));
                  })}
                ></void-input>
                <void-field-helper>Lowercase letters, digits, '.', '_' or '-'.</void-field-helper>
              </void-field>
              <void-field label="Description">
                <void-textarea name="description" rows={3} autosize value={description()} ref={listen('void-input', (e: Event) => setDescription(eventValue(e)))}></void-textarea>
              </void-field>
              <void-split>
                <void-field label="Target date">
                  <void-input type="date" name="target_date" value={target()} ref={listen('void-input', (e: Event) => setTarget(eventValue(e)))}></void-input>
                </void-field>
                <Show when={!editing()}>
                  <void-field label="Status">
                    <void-select>
                      <select name="status" value={status()} onChange={(e: Event) => setStatus((e.target as HTMLSelectElement).value as 'planned' | 'active')}>
                        <option value="planned">Planned (below the cutline)</option>
                        <option value="active">Active (lowest-ranked)</option>
                      </select>
                    </void-select>
                  </void-field>
                </Show>
              </void-split>
              <Show when={error()}>
                <void-banner color="error">
                  <void-banner-description>{error()}</void-banner-description>
                </void-banner>
              </Show>
            </void-stack>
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
          <form onSubmit={(e: Event) => { e.preventDefault(); void submit(); }}>
            <void-stack gap="stack">
              <Show when={props.openItems !== undefined}>
                <p data-void-type="caption" data-testid="open-items">
                  {props.openItems} open item{props.openItems === 1 ? '' : 's'} will be carried over.
                </p>
              </Show>
              <void-field label="Carry open items to">
                <void-select>
                  <select name="carry_over_milestone_id" value={carry()} onChange={(e: Event) => setCarry((e.target as HTMLSelectElement).value)}>
                    <option value="">Automatic — next active, else first planned, else unassigned</option>
                    <For each={props.others}>
                      {(m) => <option value={m.id}>{milestoneLabel(m)}{m.status === 'planned' ? ' (planned)' : ''}</option>}
                    </For>
                  </select>
                </void-select>
              </void-field>
              <void-field label="Promote next planned milestone">
                <void-select>
                  <select name="promote_next" value={promote()} onChange={(e: Event) => setPromote((e.target as HTMLSelectElement).value as 'default' | 'true' | 'false')}>
                    <option value="default">Only if no active milestone remains</option>
                    <option value="true">Always</option>
                    <option value="false">Never</option>
                  </select>
                </void-select>
              </void-field>
              <Show when={error()}>
                <void-banner color="error">
                  <void-banner-description>{error()}</void-banner-description>
                </void-banner>
              </Show>
            </void-stack>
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

/** Most milestones the link dialog lists at once; the search finds the rest. */
const LINK_RESULTS = 20;

interface LinkProps {
  open: boolean;
  /** The parent the picked milestones are linked below. */
  milestone: Milestone | null;
  /** Milestones linked directly below and above it. */
  children: Milestone[];
  parents: Milestone[];
  /** Readable name of a milestone's scope ("Organization", "Project Flow"). */
  scopeName: (m: Milestone) => string;
  onLink: (id: string, childId: string) => Promise<void>;
  onUnlink: (id: string, childId: string) => Promise<void>;
  onClose: () => void;
}

/** Links and unlinks milestones of any readable scope below a milestone. */
export function MilestoneLinkDialog(props: LinkProps) {
  const [query, setQuery] = createSignal('');
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal('');

  useBusy(() => props.open);

  const [all] = createResource(
    () => (props.open ? props.milestone?.id : undefined),
    async () => sortMilestones((await milestonesAPI.list()) ?? [])
  );

  const matches = createMemo(() => {
    const q = query().trim().toLowerCase();
    // A parent (or the milestone itself) below it would close a cycle.
    const hidden = new Set([props.milestone?.id, ...props.children.map((m) => m.id), ...props.parents.map((m) => m.id)]);
    return (all() ?? []).filter(
      (m) => !hidden.has(m.id) && (!q || `${m.name}\n${m.key}\n${props.scopeName(m)}`.toLowerCase().includes(q))
    );
  });

  function close() {
    setQuery('');
    setError('');
    props.onClose();
  }

  async function change(fn: (id: string, childId: string) => Promise<void>, child: Milestone) {
    const m = props.milestone;
    if (!m || busy()) return;
    setBusy(true);
    setError('');
    try {
      await fn(m.id, child.id);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  function row(m: Milestone, linked: boolean) {
    return (
      <void-row data-milestone={m.id}>
        <void-row-text>
          <span>{m.name}</span>
          <span data-void-type="caption">{props.scopeName(m)} · {m.key} · {m.status}</span>
        </void-row-text>
        <void-button
          size="sm"
          variant={linked ? 'ghost' : 'outline'}
          data-action={linked ? 'unlink-milestone' : 'link-milestone'}
          aria-label={`${linked ? 'Unlink' : 'Link'} ${m.name}`}
          disabled={busy()}
          onClick={() => void change(linked ? props.onUnlink : props.onLink, m)}
        >
          {linked ? 'Unlink' : 'Link'}
        </void-button>
      </void-row>
    );
  }

  return (
    <void-dialog open={props.open || undefined} size="md" aria-label="Link milestones" ref={listen('void-close', close)}>
      <void-dialog-title>Link milestones to {props.milestone?.name ?? 'milestone'}</void-dialog-title>
      <void-dialog-body>
        <Show when={props.open && props.milestone}>
          <void-stack gap="stack">
            <p data-void-type="caption">Items of linked milestones roll up into this one, also from other projects and teams.</p>
            <Show when={error() || all.error}>
              <void-banner color="error" data-testid="link-error">
                <void-banner-description>{error() || 'Failed to load milestones'}</void-banner-description>
              </void-banner>
            </Show>
            <Show when={props.children.length > 0}>
              <void-rows aria-label="Linked milestones" data-list="linked">
                <For each={props.children}>{(m) => row(m, true)}</For>
              </void-rows>
            </Show>
            <void-input
              type="search"
              size="sm"
              aria-label="Search milestones"
              placeholder="Search name, key, project or team"
              value={query()}
              ref={listen('void-input', (e: Event) => setQuery(eventValue(e)))}
            ></void-input>
            <Show when={all()} fallback={<Show when={!all.error}><void-skeleton shape="text" /></Show>}>
              <Show when={matches().length > 0} fallback={<p data-void-type="caption">No other milestones found</p>}>
                <void-rows aria-label="Milestones to link" data-list="candidates">
                  <For each={matches().slice(0, LINK_RESULTS)}>{(m) => row(m, false)}</For>
                </void-rows>
              </Show>
              <Show when={matches().length > LINK_RESULTS}>
                <p data-void-type="caption">Showing {LINK_RESULTS} of {matches().length}. Search to narrow them down.</p>
              </Show>
            </Show>
          </void-stack>
        </Show>
      </void-dialog-body>
      <void-dialog-actions>
        <void-button variant="filled" data-action="close-links" onClick={close}>Done</void-button>
      </void-dialog-actions>
    </void-dialog>
  );
}
