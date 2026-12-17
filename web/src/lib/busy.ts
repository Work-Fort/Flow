// SPDX-License-Identifier: Apache-2.0
// Tells the host shell when a page reload would lose work. Scope waits for
// `data-wf-busy` to disappear from the mount element before it reloads.
import { createContext, createEffect, createMemo, useContext } from 'solid-js';

export const BUSY_ATTR = 'data-wf-busy';

export interface BusyTracker {
  /** Marks the app busy until the returned function is called. */
  hold: () => () => void;
}

/** Keeps `data-wf-busy="true"` on `el` while at least one hold is active. */
export function createBusyTracker(el: HTMLElement): BusyTracker {
  let holds = 0;
  return {
    hold() {
      if (holds++ === 0) el.setAttribute(BUSY_ATTR, 'true');
      let released = false;
      return () => {
        if (released) return;
        released = true;
        if (--holds === 0) el.removeAttribute(BUSY_ATTR);
      };
    },
  };
}

// `null` default: optional context, so views also render without a provider.
export const BusyContext = createContext<BusyTracker | null>(null);

/**
 * Holds the busy flag while `busy()` is true and the calling component is
 * mounted. Does nothing outside a `BusyContext` provider.
 */
export function useBusy(busy: () => boolean): void {
  const tracker = useContext(BusyContext);
  if (!tracker) return;
  // Memoized so the flag does not blink when `busy` re-evaluates to true.
  const active = createMemo(() => !!busy());
  createEffect(active, (on) => (on ? tracker.hold() : undefined));
}
