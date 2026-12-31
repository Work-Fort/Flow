// SPDX-License-Identifier: Apache-2.0
// A work item's ID exactly as people type and copy it: in the monospace face
// and its own case, also inside labels that the theme sets in capitals. The ID
// and the icon beside it are one quiet button that copies the ID.
import { createSignal, onCleanup } from 'solid-js';

const COPY = 'M9 9h11v11H9zM5 15H4V4h11v1';
const CHECK = 'M5 12.5l4.5 4.5L19 7.5';
const CROSS = 'M6 6l12 12M18 6L6 18';

/** How long the result of a copy stays shown. */
const FEEDBACK_MS = 2000;

const OWN_CASE = { 'text-transform': 'none', 'letter-spacing': 'normal' } as const;

export function ItemID(props: { id: string }) {
  const [result, setResult] = createSignal<'copied' | 'failed' | null>(null);
  let timer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(timer));

  const resultText = () => (result() === 'copied' ? 'Copied' : result() === 'failed' ? 'Could not copy' : '');

  async function copy() {
    let next: 'copied' | 'failed' = 'copied';
    try {
      await navigator.clipboard.writeText(props.id);
    } catch {
      // Refused, or no clipboard at all outside a secure context.
      next = 'failed';
    }
    clearTimeout(timer);
    setResult(next);
    timer = setTimeout(() => setResult(null), FEEDBACK_MS);
  }

  return (
    // The ID may stand in a row that opens on click: neither the button nor the
    // result beside it may open it.
    <span
      onClick={(e: MouseEvent) => e.stopPropagation()}
      style={{ position: 'relative', display: 'inline-flex', 'align-items': 'center', 'white-space': 'nowrap', ...OWN_CASE }}
    >
      <button
        type="button"
        data-action="copy-id"
        title="Copy ID"
        aria-label={`Copy ID ${props.id}`}
        onClick={copy}
        style={{
          display: 'inline-flex',
          'align-items': 'center',
          gap: '0.375em',
          // A taller target that does not make its line taller or move the ID.
          // It grows downwards only: the title above is often a link.
          padding: '0 0.375rem 0.625rem',
          margin: '0 -0.375rem -0.625rem',
          border: '0',
          background: 'none',
          color: 'inherit',
          font: 'inherit',
          cursor: 'pointer',
          // No zoom on a double tap, so a tap copies at once.
          'touch-action': 'manipulation',
          ...OWN_CASE,
        }}
      >
        <span data-item-id="" style={{ 'font-family': 'var(--void-font-mono)', ...OWN_CASE }}>
          {props.id}
        </span>
        <svg viewBox="0 0 24 24" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d={result() === 'copied' ? CHECK : result() === 'failed' ? CROSS : COPY} />
        </svg>
      </button>
      {/* To the right and no taller than the line: a tooltip would reach into
          the title, which stands above the ID in the queue and the drawer and
          below it on the item's page. Over what follows, so nothing moves. */}
      <span
        role="status"
        style={{
          position: 'absolute',
          'inset-block': '0',
          'inset-inline-start': '100%',
          'z-index': '1',
          display: 'inline-flex',
          'align-items': 'center',
          'margin-inline-start': '0.375rem',
          'padding-inline': result() ? '0.375rem' : '0',
          'border-radius': 'var(--void-radius-sm)',
          background: 'var(--void-color-text)',
          color: 'var(--void-color-text-on-accent)',
        }}
      >
        {resultText()}
      </span>
    </span>
  );
}
