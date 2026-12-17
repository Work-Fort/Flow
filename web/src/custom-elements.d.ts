// SPDX-License-Identifier: Apache-2.0
// Ambient JSX declarations for CSS-only @voidable/ui pattern elements that
// have no custom-element class (so are not covered by
// `@voidable/ui/types/solid2`).
import type { JSX } from '@solidjs/web';

type VoidStackProps = JSX.HTMLAttributes<HTMLElement> & {
  gap?: 'tight' | 'inside' | 'stack' | 'group' | 'section';
};

type VoidEmptyProps = JSX.HTMLAttributes<HTMLElement> & {
  bordered?: boolean;
  size?: 'sm' | 'md';
};

declare module '@solidjs/web' {
  namespace JSX {
    interface IntrinsicElements {
      'void-rows': JSX.HTMLAttributes<HTMLElement>;
      'void-row': JSX.HTMLAttributes<HTMLElement>;
      'void-row-text': JSX.HTMLAttributes<HTMLElement>;
      'void-stack': VoidStackProps;
      'void-actions': JSX.HTMLAttributes<HTMLElement>;
      'void-empty': VoidEmptyProps;
      'void-toolbar': JSX.HTMLAttributes<HTMLElement>;
    }
  }
}
