// SPDX-License-Identifier: Apache-2.0
// A work item's ID exactly as people type and copy it: in the monospace face
// and its own case, also inside labels that the theme sets in capitals.
export function ItemID(props: { id: string }) {
  return (
    <span data-item-id="" style={{ 'font-family': 'var(--void-font-mono)', 'text-transform': 'none', 'letter-spacing': 'normal' }}>
      {props.id}
    </span>
  );
}
