// SPDX-License-Identifier: Apache-2.0
// The initials of a person or agent on a color of their own, the same one
// everywhere the name is shown. Voidable picks it from the name.
import { initials } from '../lib/media';

/** Decorative: the name stands beside it. */
export function PrincipalAvatar(props: { name: string; size?: string }) {
  return (
    <void-avatar
      size="sm"
      color="auto"
      color-key={props.name}
      initials={initials(props.name)}
      alt=""
      aria-hidden="true"
      style={{
        flex: 'none',
        ...(props.size ? { 'inline-size': props.size, 'block-size': props.size, 'font-size': `calc(${props.size} * 5 / 12)` } : {}),
      }}
    ></void-avatar>
  );
}
