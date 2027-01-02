// SPDX-License-Identifier: Apache-2.0
// "Add a date" on an Action Queue row without a due date: a calendar that
// saves the day that is picked.
import { createSignal, Show } from 'solid-js';
import { endOfDay, today } from '../lib/due-groups';
import { eventValue, listen } from '../lib/events';
import { workItemsAPI } from '../stores/work-items';

interface Props {
  itemId: string;
  onSaved: () => void;
  onError: (err: unknown) => void;
}

export function AddDueDate(props: Props) {
  const [open, setOpen] = createSignal(false);
  const [busy, setBusy] = createSignal(false);

  async function save(day: string) {
    if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || busy()) return;
    setOpen(false);
    setBusy(true);
    try {
      await workItemsAPI.patch(props.itemId, { fields_patch: { due_at: endOfDay(day) } });
      props.onSaved();
    } catch (err) {
      props.onError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <void-popover
      open={open() || undefined}
      ref={[listen('void-open', () => setOpen(true)), listen('void-close', () => setOpen(false))]}
    >
      <void-popover-trigger>
        <button type="button" class="flow-aq-quiet" data-action="add-due-date" disabled={busy()}>
          <svg viewBox="0 0 24 24" width="1.1em" height="1.1em" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M5 5h14a1 1 0 0 1 1 1v13a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1M4 10h16M8 3v4M16 3v4" />
          </svg>
          Add a date
        </button>
      </void-popover-trigger>
      <void-popover-content>
        <Show when={open()}>
          <void-calendar
            size="sm"
            aria-label="Add a date"
            min={today()}
            ref={listen('void-change', (e: Event) => {
              e.stopPropagation();
              void save(eventValue(e));
            })}
          ></void-calendar>
        </Show>
      </void-popover-content>
    </void-popover>
  );
}
