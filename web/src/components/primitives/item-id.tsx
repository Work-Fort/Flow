// SPDX-License-Identifier: Apache-2.0
// A work item's ID exactly as people type and copy it: in the monospace face
// and its own case, also inside labels that the theme sets in capitals. A quiet
// button beside it copies the ID.
import { createSignal, onCleanup } from 'solid-js';
import { VISUALLY_HIDDEN } from '../../lib/visually-hidden';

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

  async function copy(e: MouseEvent) {
    // The ID may stand in a row or card that opens on click.
    e.stopPropagation();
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
    <span style={{ position: 'relative', display: 'inline-flex', 'align-items': 'center', gap: '0.25em', 'white-space': 'nowrap', ...OWN_CASE }}>
      <span data-item-id="" style={{ 'font-family': 'var(--void-font-mono)', ...OWN_CASE }}>
        {props.id}
      </span>
      {/* Open while there is a result to show: a touch screen has no hover. */}
      <void-tooltip open={result() ? true : undefined}>
        <void-tooltip-trigger>
          <button
            type="button"
            data-action="copy-id"
            aria-label="Copy ID"
            onClick={copy}
            style={{
              display: 'inline-flex',
              padding: '0.375rem',
              // A target of 24px that does not make its line taller.
              'margin-block': '-0.375rem',
              border: '0',
              background: 'none',
              color: 'inherit',
              cursor: 'pointer',
            }}
          >
            <svg viewBox="0 0 24 24" width="12" height="12" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <path d={result() === 'copied' ? CHECK : result() === 'failed' ? CROSS : COPY} />
            </svg>
          </button>
        </void-tooltip-trigger>
        <void-tooltip-content>{resultText() || 'Copy ID'}</void-tooltip-content>
      </void-tooltip>
      <span role="status" style={VISUALLY_HIDDEN}>{resultText()}</span>
    </span>
  );
}
