// SPDX-License-Identifier: Apache-2.0
// The initials of a person or agent on a colour of their own, the same one
// everywhere the name is shown.
import { initials } from '../lib/media';

function hue(name: string): number {
  let h = 0;
  for (const c of name) h = (h * 31 + c.codePointAt(0)!) % 360;
  return h;
}

/** Decorative: the name stands beside it. */
export function PrincipalAvatar(props: { name: string; size?: string }) {
  return (
    <void-avatar
      size="sm"
      initials={initials(props.name)}
      alt=""
      aria-hidden="true"
      style={{
        flex: 'none',
        // Dark enough for white initials in both colour schemes.
        background: `oklch(0.45 0.13 ${hue(props.name)})`,
        color: '#fff',
        ...(props.size ? { 'inline-size': props.size, 'block-size': props.size, 'font-size': `calc(${props.size} * 5 / 12)` } : {}),
      }}
    ></void-avatar>
  );
}
