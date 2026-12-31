// SPDX-License-Identifier: Apache-2.0
// The approval subject of the gate an open item is at: the one exact action an
// approval there is for. An approval sends the digest of the subject shown, so
// a subject that changes under the reader has to be read and approved again.
import { createEffect, createMemo, createSignal, untrack } from 'solid-js';
import { createResource } from './resource';
import { fetchItemGate, type ApprovalSubject, type ItemGate } from '../stores/item-gate';

export interface GateAt {
  itemId: string;
  stepId: string;
  /** Changes when the item does; the subject is then read again. */
  version: string;
  /** The gate step is set up with a subject, so an approval needs one. */
  needsSubject: boolean;
}

export interface GateSubjectState {
  subject: () => ApprovalSubject | undefined;
  /** Whether the caller may approve here; true until the server says otherwise. */
  canApprove: () => boolean;
  /** The same for rejecting. */
  canReject: () => boolean;
  /** The gate needs a subject, but the server has none it could approve. */
  missing: () => boolean;
  /** Why the gate could not be read. */
  error: () => unknown;
  /** Whether an approval can be sent: the reader sees what it is for. */
  ready: () => boolean;
  /** The subject shown replaced another one, and nobody approved since. */
  changed: () => boolean;
  /** The reader goes on with the subject shown. */
  acknowledge: () => void;
  /** Reads the gate again after it could not be read. */
  retry: () => void;
  /**
   * Reads the gate again after an approval for `sent` was refused. True when
   * it now holds another subject, which then shows as changed.
   */
  reload: (sent: string | undefined) => Promise<boolean>;
}

/** Follows the gate of `at()`; undefined while the item is not at a gate. */
export function createGateSubject(at: () => GateAt | undefined): GateSubjectState {
  const visit = createMemo(() => {
    const a = at();
    return a && `${a.itemId}|${a.stepId}`;
  });
  const key = createMemo(() => visit() && `${visit()}|${at()!.version}`);
  const [resource, { refetch }] = createResource(key, async (): Promise<{ visit: string; gate: ItemGate }> => {
    const a = untrack(at)!;
    return { visit: `${a.itemId}|${a.stepId}`, gate: await fetchItemGate(a.itemId) };
  });
  // The resource keeps its last value, which may be another item's.
  const gate = createMemo(() => {
    const r = resource();
    return r && r.visit === visit() ? r.gate : undefined;
  });
  const subject = () => gate()?.subject;

  const [changed, setChanged] = createSignal(false, { ownedWrite: true });
  let seen: { visit: string; digest?: string } | undefined;
  createEffect(
    () => ({ visit: visit(), gate: gate() }),
    ({ visit: v, gate: g }) => {
      if (seen?.visit !== v) {
        seen = undefined;
        setChanged(false);
      }
      if (!v || !g) return;
      const digest = g.subject?.digest;
      if (seen && digest && digest !== seen.digest) setChanged(true);
      seen = { visit: v, digest };
    }
  );

  const error = () => (gate() || resource.loading ? undefined : resource.error);
  return {
    subject,
    canApprove: () => gate()?.canApprove ?? true,
    canReject: () => gate()?.canReject ?? true,
    missing: () => !!at()?.needsSubject && !!gate() && !subject(),
    error,
    ready: () => !!subject() || (!at()?.needsSubject && (!!gate() || !!error())),
    changed,
    acknowledge: () => setChanged(false),
    retry: () => void refetch(),
    reload: async (sent) => {
      const before = untrack(visit);
      const fresh = await refetch();
      const digest = fresh?.gate.subject?.digest;
      if (!before || fresh?.visit !== before || untrack(visit) !== before || !digest || digest === sent) return false;
      setChanged(true);
      return true;
    },
  };
}
