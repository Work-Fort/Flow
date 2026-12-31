// SPDX-License-Identifier: Apache-2.0
/** Style of text that only screen readers get, such as what an empty cell means. */
export const VISUALLY_HIDDEN = {
  position: 'absolute',
  'inline-size': '1px',
  'block-size': '1px',
  overflow: 'hidden',
  'clip-path': 'inset(50%)',
  'white-space': 'nowrap',
} as const;
